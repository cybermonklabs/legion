import { afterAll, afterEach, beforeEach, expect, test } from "bun:test";
import {
  notifyManager,
  onlineManager,
  QueryClient,
  QueryClientProvider,
} from "@tanstack/react-query";
import { act, cleanup, render, renderHook, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";

import { installFakeLiveSockets } from "../../__tests__/live-socket-harness";
import { answerRequests } from "../../__tests__/network";
import { useEventFeed } from "../../api/event-feed";
import { eventRefreshTargets } from "../../api/event-refresh";
import { liveSocketFor } from "../../api/live-socket";
import { whoAmIQuery } from "../../api/queries";
import { refreshQueries } from "../../api/query-refresh";
import type { DispatchEvent, IssueSummary } from "../../api/types";
import { userPreferenceStorageKey } from "../shell/userPreference";
import { issue } from "./issues-across-fixture";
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
  holdReread?: Promise<void>,
  failRead?: (offset: number) => boolean,
  onRead?: (search: string) => void,
  listReply?: (params: URLSearchParams) => Response
) {
  const reads: string[] = [];
  const rankReads: string[][] = [];
  answerRequests(
    http.get("/api/v2/issues", async ({ request }) => {
      const query = new URL(request.url);
      reads.push(query.search);
      onRead?.(query.search);
      if (reads.length > 1) await holdReread;
      if (listReply !== undefined) return listReply(query.searchParams);
      const offset = Number(query.searchParams.get("offset"));
      if (failRead?.(offset) === true) {
        return Response.json({ code: "INTERNAL", error: "Read failed" }, { status: 500 });
      }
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

test("an access change clears displayed rows and rank while an older list answer is still out", async () => {
  window.localStorage.setItem(PREVIEW_KEY, "on");
  const hidden = issue("AA-2");
  const visible = issue("BB-1");
  const { client, rankReads } = renderPage([hidden, visible], (keys) =>
    Response.json({
      order: keys.map((key) => ({
        done_boundary: [],
        inherits: key === "BB-1" && keys.includes("AA-2"),
        issue: key,
        rank_chain: [],
        rank_inputs: keys.includes("AA-2") ? ["AA-2"] : [],
        rank_source: keys.includes("AA-2") ? "AA-2" : undefined,
      })),
      read_at: hidden.updated_at,
      stack_lending: [],
    })
  );
  expect(await screen.findByText(/^Ranked by/)).toBeVisible();
  expect(screen.getByRole("row", { name: "AA-2 Work AA-2" })).toBeVisible();

  const old = Promise.withResolvers<void>();
  const newRead = Promise.withResolvers<void>();
  const requests: string[] = [];
  answerRequests(
    http.get("/api/v2/issues", async ({ request }) => {
      requests.push(new URL(request.url).search);
      const former = requests.length === 1;
      await (former ? old.promise : newRead.promise);
      const items = former ? [hidden, visible] : [visible];
      return Response.json({ items, limit: 100, offset: 0, total: items.length });
    })
  );
  const sockets = installFakeLiveSockets();
  const feed = renderHook(() => useEventFeed(), {
    wrapper: ({ children }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>,
  });
  try {
    const socket = sockets.latest();
    act(() => socket.open());
    const { sub } = socket.subscribed("events");
    act(() => socket.receive({ type: "events_start", sub, since: "0", replay_complete: true }));
    act(() => {
      void client.refetchQueries({ queryKey: ["issues-across"] });
    });
    await waitFor(() => expect(requests).toHaveLength(1));
    await act(async () => {
      socket.receive({
        type: "event",
        sub,
        id: "3",
        event: {
          actor: { kind: "user", id: "alice" },
          created_at: hidden.updated_at,
          id: 3,
          issue_key: null,
          notify: false,
          payload: { change: "person_removed", project: "AA", visibility: "private" },
          project: "AA",
          seq: 3,
          type: "project.access_changed",
        },
      });
    });
    expect(screen.queryByRole("table", { name: "Issues across projects" })).toBeNull();
    expect(screen.queryByText(/^Ranked by/)).toBeNull();
    await act(async () => old.resolve());
    await waitFor(() =>
      expect(requests).toEqual([
        "?limit=100&offset=0&open=true&sort=rank",
        "?limit=100&offset=0&open=true&sort=rank",
      ])
    );
    expect(screen.queryByText("Work AA-2")).toBeNull();
    expect(screen.queryByText(/^Ranked by/)).toBeNull();
    await act(async () => newRead.resolve());
    expect(await screen.findByRole("row", { name: "BB-1 Work BB-1" })).toBeVisible();
    await waitFor(() => expect(rankReads).toEqual([["AA-2", "BB-1"], ["BB-1"]]));
    expect(screen.queryByText("Work AA-2")).toBeNull();
    expect(screen.queryByText(/^Ranked by/)).toBeNull();
  } finally {
    feed.unmount();
    liveSocketFor(client).close();
    sockets.restore();
    old.resolve();
    newRead.resolve();
  }
});

test.each([
  {
    type: "project.access_changed",
    project: "AA",
    payload: { change: "person_removed", project: "AA", visibility: "private" },
  },
  { type: "access_group.changed", payload: { change: "updated", name: "archive-readers" } },
] as const)("the project filter clears an old project name on $type before its replacement read answers", async (change) => {
  window.localStorage.setItem(PREVIEW_KEY, "on");
  const project = (key: string, name: string) => ({
    key,
    name,
    created_at: issue(`${key}-1`).created_at,
    gated_steps: [],
    open_asks: 0,
    proven_sessions: false,
  });
  const lost = project("AA", "Private archive");
  const visible = project("BB", "Beta");
  const old = Promise.withResolvers<void>();
  const fresh = Promise.withResolvers<void>();
  let reads = 0;
  answerRequests(
    http.get("/api/v1/projects", async () => {
      reads += 1;
      if (reads === 1) return Response.json([lost, visible]);
      if (reads === 2) {
        await old.promise;
        return Response.json([lost, visible]);
      }
      await fresh.promise;
      return Response.json([visible]);
    })
  );
  const { client } = renderPage();
  const sockets = installFakeLiveSockets();
  const feed = renderHook(() => useEventFeed(), {
    wrapper: ({ children }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>,
  });
  try {
    const socket = sockets.latest();
    act(() => socket.open());
    const { sub } = socket.subscribed("events");
    act(() => socket.receive({ type: "events_start", sub, since: "0", replay_complete: true }));
    const user = userEvent.setup();
    await user.click(screen.getByRole("button", { name: "Filter" }));
    const filter = within(await screen.findByRole("dialog", { name: "Filter" }));
    await user.click(filter.getByRole("button", { name: "Project" }));
    expect(await screen.findByRole("option", { name: "AA · Private archive" })).toBeVisible();

    act(() => {
      void client.refetchQueries({ queryKey: ["projects"], exact: true });
    });
    await waitFor(() => expect(reads).toBe(2));
    await act(async () => {
      socket.receive({
        type: "event",
        sub,
        id: "3",
        event: {
          actor: { kind: "user", id: "alice" },
          created_at: lost.created_at,
          id: 3,
          issue_key: null,
          notify: false,
          seq: 3,
          ...change,
        },
      });
    });
    expect(screen.queryByRole("option", { name: "AA · Private archive" })).toBeNull();
    expect(client.getQueryData(["projects"])).toBeUndefined();
    await act(async () => old.resolve());
    await waitFor(() => expect(reads).toBe(3));
    expect(screen.queryByRole("option", { name: "AA · Private archive" })).toBeNull();
    await act(async () => fresh.resolve());
    expect(await screen.findByRole("option", { name: "BB · Beta" })).toBeVisible();
    expect(screen.queryByRole("option", { name: "AA · Private archive" })).toBeNull();
  } finally {
    feed.unmount();
    liveSocketFor(client).close();
    sockets.restore();
    old.resolve();
    fresh.resolve();
  }
});

test.each([403, 404, 503])(
  "a %i list refresh refusal replaces previously visible rows and restarts at the first page on Retry",
  async (status) => {
    window.localStorage.setItem(PREVIEW_KEY, "on");
    const before = Array.from({ length: 101 }, (_, index) => issue(`AA-${index + 1}`));
    const after = Array.from({ length: 101 }, (_, index) => issue(`BB-${index + 1}`));
    const { client } = renderPage(before);
    expect(await screen.findByRole("row", { name: "AA-1 Work AA-1" })).toBeVisible();
    expect((await screen.findAllByText("Own delivery rank")).length).toBeGreaterThan(0);
    await userEvent.setup().click(screen.getByRole("button", { name: "Show more" }));
    expect(await screen.findByText("101 open issues in board order.")).toBeVisible();
    const requests: string[] = [];
    answerRequests(
      http.get("/api/v2/issues", ({ request }) => {
        const search = new URL(request.url).searchParams;
        requests.push(search.toString());
        const offset = Number(search.get("offset"));
        return requests.length === 1
          ? Response.json({ code: "TEST_REFUSAL", error: "Read refused" }, { status })
          : Response.json({
              items: after.slice(offset, offset + 100),
              limit: 100,
              offset,
              total: after.length,
            });
      })
    );
    await act(async () => {
      await client.refetchQueries({ queryKey: ["issues-across"] });
    });
    expect(screen.queryByRole("table", { name: "Issues across projects" })).toBeNull();
    expect(screen.queryByText("Own delivery rank")).toBeNull();
    const failed = await screen.findByText("Could not load open issues.");
    expect(failed).toBeVisible();
    await userEvent.setup().click(screen.getByRole("button", { name: /^Retry$/ }));
    expect(await screen.findByRole("row", { name: "BB-1 Work BB-1" })).toBeVisible();
    expect(screen.getByText("Showing 100 of 101 open issues in board order.")).toBeVisible();
    expect(requests).toEqual([
      "limit=100&offset=0&open=true&sort=rank",
      "limit=100&offset=0&open=true&sort=rank",
    ]);
  }
);

test("a refusal from a targeted cursor page refresh clears the displayed list", async () => {
  window.localStorage.setItem(PREVIEW_KEY, "on");
  const first = Array.from({ length: 100 }, (_, index) => issue(`AA-${index + 1}`));
  const tail = issue("BB-1");
  const reads: (string | null)[] = [];
  const { client } = renderPage(first, undefined, undefined, undefined, undefined, (params) => {
    const cursor = params.get("cursor");
    reads.push(cursor);
    if (reads.length === 3) {
      return Response.json({ code: "TEST_REFUSAL", error: "Read refused" }, { status: 503 });
    }
    return Response.json({
      items: cursor === null ? first : [tail],
      limit: 100,
      offset: 0,
      total: 101,
      next_cursor: cursor === null ? "next-page" : null,
    });
  });
  expect(await screen.findByText("Showing 100 of 101 open issues in board order.")).toBeVisible();
  await userEvent.setup().click(screen.getByRole("button", { name: "Show more" }));
  expect(await screen.findByText("101 open issues in board order.")).toBeVisible();
  await act(async () => {
    refreshQueries(
      client,
      eventRefreshTargets(
        issueWrite("issue.updated", {
          ...tail,
          ancestors: [],
          changed: ["title"],
          external_links: [],
          number: 1,
          project: "BB",
        }),
        "alice"
      )
    );
  });
  await waitFor(() => {
    expect(reads).toEqual([null, "next-page", "next-page"]);
    expect(client.isFetching()).toBe(0);
  });
  expect(screen.queryByRole("table", { name: "Issues across projects" })).toBeNull();
  expect(screen.getByText("Could not load open issues.")).toBeVisible();
});

test("only the canonical title of the first listed issue carries the scale timing marker", async () => {
  window.localStorage.setItem(PREVIEW_KEY, "on");
  renderPage();
  const first = await screen.findByRole("link", { name: "BB-1 Work BB-1" });
  const second = await screen.findByRole("link", { name: "AA-2 Work AA-2" });
  const title = within(first).getByText("Work BB-1");
  expect(title.tagName).toBe("SPAN");
  expect(title).toHaveAttribute("elementtiming", "issues-list-first-row");
  expect(within(second).getByText("Work AA-2")).not.toHaveAttribute("elementtiming");
  expect(document.querySelectorAll('[elementtiming="issues-list-first-row"]')).toHaveLength(1);
});

test("the order of the rows follows board rank, not the keys sorted for the rank read", async () => {
  window.localStorage.setItem(PREVIEW_KEY, "on");
  const { rankReads } = renderPage();
  const rows = await screen.findAllByRole("row", { name: /Work / });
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
      client.setQueryData(["issues-across-rank", "alice", ["AA-2"]], {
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

function scrollTo(scroller: HTMLElement, top: number, wheel: boolean, wait = 300): Promise<void> {
  return act(async () => {
    if (wheel) scroller.dispatchEvent(new WheelEvent("wheel", { bubbles: true, deltaY: top }));
    scroller.scrollTop = top;
    scroller.dispatchEvent(new Event("scroll"));
    await Bun.sleep(wait);
  });
}

test("a create event with the end of the loaded rows drawn reads the next page once", async () => {
  window.localStorage.setItem(PREVIEW_KEY, "on");
  viewportHeight = 4740;
  const items = Array.from({ length: 100 }, (_, index) => issue(`AA-${index + 1}`));
  const { client, reads } = renderPage(items);
  expect(await screen.findByRole("row", { name: "AA-100 Work AA-100" })).toBeVisible();
  await createIssueLive(client, items, "AA-101");
  expect(await screen.findByRole("row", { name: "AA-101 Work AA-101" })).toBeVisible();
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(reads).toEqual([
    "?limit=100&offset=0&open=true&sort=rank",
    "?limit=100&offset=0&open=true&sort=rank",
    "?limit=100&offset=100&open=true&sort=rank",
  ]);
});

test("the end drawn while a live reread is in flight reads the next page once the reread settles", async () => {
  window.localStorage.setItem(PREVIEW_KEY, "on");
  const reread = Promise.withResolvers<void>();
  const items = Array.from({ length: 101 }, (_, index) => issue(`AA-${index + 1}`));
  const { client, reads } = renderPage(items, undefined, reread.promise);
  expect(await screen.findByText("Showing 100 of 101 open issues in board order.")).toBeVisible();
  await waitFor(() => expect(client.isFetching()).toBe(0));
  await createIssueLive(client, items, "AA-102");
  await waitFor(() => expect(reads).toHaveLength(2));
  await scrollTo(screen.getByTestId("issues-across-scroll"), 48 * 100, true);
  expect(screen.getByRole("row", { name: "AA-100 Work AA-100" })).toBeVisible();
  expect(reads).toEqual(Array(2).fill("?limit=100&offset=0&open=true&sort=rank"));
  await act(async () => {
    reread.resolve();
  });
  expect(await screen.findByRole("row", { name: "AA-101 Work AA-101" })).toBeVisible();
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(reads).toEqual([
    "?limit=100&offset=0&open=true&sort=rank",
    "?limit=100&offset=0&open=true&sort=rank",
    "?limit=100&offset=100&open=true&sort=rank",
  ]);
});

test("a Show more press as a live reread starts reads the next page once the reread settles", async () => {
  window.localStorage.setItem(PREVIEW_KEY, "on");
  const reread = Promise.withResolvers<void>();
  const items = Array.from({ length: 101 }, (_, index) => issue(`AA-${index + 1}`));
  const { client, reads } = renderPage(items, undefined, reread.promise);
  expect(await screen.findByText("Showing 100 of 101 open issues in board order.")).toBeVisible();
  await waitFor(() => expect(client.isFetching()).toBe(0));
  const showMore = screen.getByRole("button", { name: "Show more" });
  const created = issue("AA-102");
  items.push(created);
  act(() => {
    refreshQueries(
      client,
      eventRefreshTargets(
        issueWrite("issue.created", {
          ...created,
          ancestors: [],
          changed: ["title"],
          external_links: [],
          last_seq: 3,
          number: 102,
          project: "AA",
        }),
        "alice"
      )
    );
    showMore.click();
  });
  await waitFor(() => expect(reads).toHaveLength(2));
  expect(reads).toEqual(Array(2).fill("?limit=100&offset=0&open=true&sort=rank"));
  await act(async () => {
    reread.resolve();
  });
  await waitFor(() => expect(reads.at(-1)).toBe("?limit=100&offset=100&open=true&sort=rank"));
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(reads).toHaveLength(3);
});

test("the end drawn while a reread waits offline reads the next page once back online", async () => {
  window.localStorage.setItem(PREVIEW_KEY, "on");
  const items = Array.from({ length: 101 }, (_, index) => issue(`AA-${index + 1}`));
  const { client, reads } = renderPage(items);
  expect(await screen.findByText("Showing 100 of 101 open issues in board order.")).toBeVisible();
  await waitFor(() => expect(client.isFetching()).toBe(0));
  onlineManager.setOnline(false);
  try {
    await createIssueLive(client, items, "AA-102");
    expect(client.getQueryState(["issues-across", "alice", "open-rank"])?.fetchStatus).toBe(
      "paused"
    );
    await scrollTo(screen.getByTestId("issues-across-scroll"), 48 * 100, true);
    expect(screen.getByRole("row", { name: "AA-100 Work AA-100" })).toBeVisible();
    expect(reads).toEqual(["?limit=100&offset=0&open=true&sort=rank"]);
    act(() => {
      onlineManager.setOnline(true);
    });
    await waitFor(() => expect(reads.at(-1)).toBe("?limit=100&offset=100&open=true&sort=rank"));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(reads).toEqual([
      "?limit=100&offset=0&open=true&sort=rank",
      "?limit=100&offset=0&open=true&sort=rank",
      "?limit=100&offset=100&open=true&sort=rank",
    ]);
  } finally {
    onlineManager.setOnline(true);
  }
});

function holdQueryNotifications(): { release: () => void } {
  const held: (() => void)[] = [];
  notifyManager.setScheduler((callback) => {
    held.push(callback);
  });
  return {
    release: () => {
      notifyManager.setScheduler((callback) => setTimeout(callback, 0));
      act(() => {
        for (const callback of held.splice(0)) callback();
      });
    },
  };
}

test("a reread that settles with the end drawn reads the next page then, and none after the reader scrolls away", async () => {
  window.localStorage.setItem(PREVIEW_KEY, "on");
  const reread = Promise.withResolvers<void>();
  const items = Array.from({ length: 101 }, (_, index) => issue(`AA-${index + 1}`));
  const nextPageReadAt: number[] = [];
  let scroller: HTMLElement | undefined;
  const { client, reads } = renderPage(items, undefined, reread.promise, undefined, (search) => {
    if (search.includes("offset=100")) nextPageReadAt.push(scroller?.scrollTop ?? -1);
  });
  expect(await screen.findByText("Showing 100 of 101 open issues in board order.")).toBeVisible();
  await waitFor(() => expect(client.isFetching()).toBe(0));
  scroller = screen.getByTestId("issues-across-scroll");
  await createIssueLive(client, items, "AA-102");
  await scrollTo(scroller, 48 * 100, true);
  expect(screen.getByRole("row", { name: "AA-100 Work AA-100" })).toBeVisible();
  const lag = holdQueryNotifications();
  try {
    reread.resolve();
    await waitFor(() =>
      expect(client.getQueryState(["issues-across", "alice", "open-rank"])?.fetchStatus).toBe(
        "idle"
      )
    );
    await scrollTo(scroller, 0, true);
  } finally {
    lag.release();
  }
  await act(async () => {
    await Bun.sleep(300);
  });
  expect(scroller.scrollTop).toBe(0);
  expect(reads).toEqual([
    "?limit=100&offset=0&open=true&sort=rank",
    "?limit=100&offset=0&open=true&sort=rank",
    "?limit=100&offset=100&open=true&sort=rank",
  ]);
  expect(nextPageReadAt).toEqual([48 * 100]);
});

test("a page that lands before it renders binds the next press and its failure to the offset fetched", async () => {
  window.localStorage.setItem(PREVIEW_KEY, "on");
  const items = Array.from({ length: 301 }, (_, index) => issue(`AA-${index + 1}`));
  const { client, reads } = renderPage(items, undefined, undefined, (offset) => offset === 200);
  expect(await screen.findByText("Showing 100 of 301 open issues in board order.")).toBeVisible();
  await waitFor(() => expect(client.isFetching()).toBe(0));
  const showMore = screen.getByRole("button", { name: "Show more" });
  const lag = holdQueryNotifications();
  try {
    act(() => showMore.click());
    await waitFor(() =>
      expect(
        client.getQueryData<{ pages: unknown[] }>(["issues-across", "alice", "open-rank"])?.pages
      ).toHaveLength(2)
    );
    await waitFor(() =>
      expect(client.getQueryState(["issues-across", "alice", "open-rank"])?.fetchStatus).toBe(
        "idle"
      )
    );
    act(() => showMore.click());
    await waitFor(() => expect(reads.at(-1)).toBe("?limit=100&offset=200&open=true&sort=rank"));
    await waitFor(() =>
      expect(client.getQueryState(["issues-across", "alice", "open-rank"])?.fetchStatus).toBe(
        "idle"
      )
    );
  } finally {
    lag.release();
  }
  expect(await screen.findByText("Could not load more issues.")).toBeVisible();
  await scrollTo(screen.getByTestId("issues-across-scroll"), 48 * 200, true);
  await act(async () => {
    await Bun.sleep(300);
  });
  expect(reads).toEqual([
    "?limit=100&offset=0&open=true&sort=rank",
    "?limit=100&offset=100&open=true&sort=rank",
    "?limit=100&offset=200&open=true&sort=rank",
  ]);
});

test("a Show more press made while a reread starts and settles before any render reads the next page", async () => {
  window.localStorage.setItem(PREVIEW_KEY, "on");
  const reread = Promise.withResolvers<void>();
  const items = Array.from({ length: 101 }, (_, index) => issue(`AA-${index + 1}`));
  const { client, reads } = renderPage(items, undefined, reread.promise);
  expect(await screen.findByText("Showing 100 of 101 open issues in board order.")).toBeVisible();
  await waitFor(() => expect(client.isFetching()).toBe(0));
  const showMore = screen.getByRole("button", { name: "Show more" });
  const created = issue("AA-102");
  items.push(created);
  const lag = holdQueryNotifications();
  try {
    await act(async () => {
      refreshQueries(
        client,
        eventRefreshTargets(
          issueWrite("issue.created", {
            ...created,
            ancestors: [],
            changed: ["title"],
            external_links: [],
            last_seq: 3,
            number: 102,
            project: "AA",
          }),
          "alice"
        )
      );
      while (
        client.getQueryState(["issues-across", "alice", "open-rank"])?.fetchStatus !== "fetching"
      ) {
        await Bun.sleep(5);
      }
      showMore.click();
      reread.resolve();
      while (
        reads.length < 2 ||
        client.getQueryState(["issues-across", "alice", "open-rank"])?.fetchStatus !== "idle"
      ) {
        await Bun.sleep(5);
      }
    });
  } finally {
    lag.release();
  }
  await waitFor(() => expect(reads.at(-1)).toBe("?limit=100&offset=100&open=true&sort=rank"));
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(reads).toEqual([
    "?limit=100&offset=0&open=true&sort=rank",
    "?limit=100&offset=0&open=true&sort=rank",
    "?limit=100&offset=100&open=true&sort=rank",
  ]);
});

test("a failed next page is read again only on Retry, even after a reread", async () => {
  window.localStorage.setItem(PREVIEW_KEY, "on");
  viewportHeight = 4740;
  let failing = true;
  const items = Array.from({ length: 101 }, (_, index) => issue(`AA-${index + 1}`));
  const { client, reads } = renderPage(
    items,
    undefined,
    undefined,
    (offset) => offset === 100 && failing
  );
  expect(await screen.findByText("Could not load more issues.")).toBeVisible();
  await createIssueLive(client, items, "AA-102");
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(reads.filter((read) => read.includes("offset=100"))).toHaveLength(1);
  failing = false;
  expect(screen.queryByRole("button", { name: "Show more" })).toBeNull();
  await userEvent.setup().click(screen.getByRole("button", { name: /^Retry/ }));
  expect(await screen.findByRole("row", { name: "AA-102 Work AA-102" })).toBeVisible();
  expect(reads.filter((read) => read.includes("offset=100"))).toHaveLength(2);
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

const STEP_KINDS = [
  "scroll down",
  "scroll up",
  "grow in view",
  "shrink in view",
  "grow above the view",
  "shrink above the view",
  "focus moves past the drawn rows",
] as const;
type StepKind = (typeof STEP_KINDS)[number];

interface Step {
  kind: StepKind;
  amount: number;
}

interface Sequence {
  name: string;
  viewport: number;
  steps: readonly Step[];
}

function seededSteps(seed: number, count: number): Step[] {
  let state = seed;
  const next = (span: number) => {
    state = (state * 1103515245 + 12345) % 2147483648;
    return Math.floor((state / 2147483648) * span);
  };
  return Array.from({ length: count }, (): Step => {
    const kind = STEP_KINDS[next(STEP_KINDS.length)] ?? "scroll down";
    return {
      kind,
      amount: kind.startsWith("scroll") ? 48 + next(10) * 40 : ([16, 24, 80, 120][next(4)] ?? 48),
    };
  });
}

const SEQUENCES: Sequence[] = [
  {
    name: "a shrink in view, then a growth above the view",
    viewport: 3160,
    steps: [
      { kind: "scroll down", amount: 80 },
      { kind: "shrink in view", amount: 16 },
      { kind: "grow above the view", amount: 80 },
    ],
  },
  {
    name: "every kind of step once",
    viewport: 3160,
    steps: STEP_KINDS.map((kind) => ({ kind, amount: kind.startsWith("scroll") ? 120 : 24 })),
  },
  {
    name: "focus walks to the end, then sizes change",
    viewport: 600,
    steps: [
      ...Array.from(
        { length: 6 },
        (): Step => ({ kind: "focus moves past the drawn rows", amount: 0 })
      ),
      { kind: "grow above the view", amount: 80 },
      { kind: "shrink above the view", amount: 16 },
      { kind: "scroll up", amount: 400 },
      { kind: "shrink in view", amount: 16 },
    ],
  },
  {
    name: "sizes change above the view",
    viewport: 2400,
    steps: [
      { kind: "scroll down", amount: 400 },
      { kind: "grow above the view", amount: 80 },
      { kind: "shrink above the view", amount: 16 },
      { kind: "scroll down", amount: 400 },
      { kind: "shrink above the view", amount: 24 },
      { kind: "grow above the view", amount: 120 },
      { kind: "scroll up", amount: 200 },
    ],
  },
  { name: "seeded sequence 7", viewport: 3160, steps: seededSteps(7, 10) },
  { name: "seeded sequence 41", viewport: 2400, steps: seededSteps(41, 10) },
];

const STEPS_TAKEN = new Map<StepKind, number>(STEP_KINDS.map((kind) => [kind, 0]));
afterAll(() => {
  console.log(`Issues list paging steps taken: ${JSON.stringify(Object.fromEntries(STEPS_TAKEN))}`);
});

test.each(SEQUENCES)(
  "the next page loads whenever the end of the loaded rows is drawn, once per page: $name",
  async ({ viewport, steps }) => {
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
    const sizeOf = (key: string | null) => (key === null ? 0 : (heights.get(key) ?? 48));
    Object.defineProperty(HTMLElement.prototype, "offsetHeight", {
      configurable: true,
      get() {
        const key = this.getAttribute("data-issue-row");
        return key === null ? offsetHeight?.get?.call(this) : sizeOf(key);
      },
    });
    const settle = () =>
      act(async () => {
        await Bun.sleep(150);
      });
    try {
      window.localStorage.setItem(PREVIEW_KEY, "on");
      viewportHeight = viewport;
      const total = 401;
      const items = Array.from({ length: total }, (_, index) => issue(`AA-${index + 1}`));
      const { client, reads } = renderPage(items);
      expect(
        await screen.findByText(`Showing 100 of ${total} open issues in board order.`)
      ).toBeVisible();
      await waitFor(() => expect(client.isFetching()).toBe(0));
      await settle();
      const scroller = screen.getByTestId("issues-across-scroll");
      const user = userEvent.setup();
      const expected: string[] = [];
      let loaded = 0;
      const drawn = () => {
        const rows = screen.getAllByRole("row", { name: /^AA-\d+ Work / });
        const spacer = scroller.querySelector("tbody > tr[aria-hidden]");
        let top = spacer instanceof HTMLElement ? Number.parseFloat(spacer.style.height) || 0 : 0;
        return rows.map((row) => {
          const start = top;
          top += sizeOf(row.getAttribute("data-issue-row"));
          return { row, index: Number(row.getAttribute("data-index")), start, end: top };
        });
      };
      const lastDrawn = () => Math.max(...drawn().map(({ index }) => index));
      const expectTheRule = async () => {
        if (loaded === 0) {
          expected.push("?limit=100&offset=0&open=true&sort=rank");
          loaded = 100;
        }
        while (lastDrawn() >= loaded - 20 && loaded < total) {
          expected.push(`?limit=100&offset=${loaded}&open=true&sort=rank`);
          loaded = Math.min(total, loaded + 100);
          await waitFor(() => expect(reads).toEqual(expected));
          await waitFor(() => expect(client.isFetching()).toBe(0));
          await settle();
        }
        expect(reads).toEqual(expected);
      };
      const resize = async (row: HTMLElement, height: number) => {
        const top = scroller.scrollTop;
        heights.set(row.getAttribute("data-issue-row") ?? "", height);
        act(() => {
          for (const observe of observers) {
            observe([{ target: row } as unknown as ResizeObserverEntry]);
          }
        });
        if (scroller.scrollTop !== top) {
          await act(async () => {
            scroller.dispatchEvent(new Event("scroll"));
          });
        }
      };
      await expectTheRule();
      for (const step of steps) {
        const top = scroller.scrollTop;
        const rows = drawn();
        const firstVisible = rows.findIndex(({ end }) => end > top);
        const visible = rows[firstVisible + 2];
        const above = rows.filter(({ end }) => end <= top).at(-1);
        let taken = true;
        if (step.kind === "scroll down" || step.kind === "scroll up") {
          const last = rows.at(-1);
          const end = last === undefined ? 0 : last.end - viewport;
          const room = last !== undefined && last.index === loaded - 1 ? end : end + 480;
          const by = step.kind === "scroll down" ? step.amount : -step.amount;
          const target = Math.max(0, Math.min(top + by, room));
          taken = target !== top;
          await scrollTo(scroller, target, step.kind === "scroll down", 150);
        } else if (step.kind === "grow in view" || step.kind === "shrink in view") {
          const height =
            step.kind === "grow in view" ? Math.max(step.amount, 64) : Math.min(step.amount, 40);
          if (visible === undefined) taken = false;
          else await resize(visible.row, height);
        } else if (step.kind === "grow above the view" || step.kind === "shrink above the view") {
          const height =
            step.kind === "grow above the view"
              ? Math.max(step.amount, 64)
              : Math.min(step.amount, 40);
          if (above === undefined) taken = false;
          else await resize(above.row, height);
        } else {
          const last = rows.at(-1);
          if (last === undefined || last.index >= loaded - 1) taken = false;
          else {
            act(() => {
              last.row.focus();
            });
            await user.keyboard("j");
            await act(async () => {
              await Bun.sleep(50);
              scroller.dispatchEvent(new Event("scroll"));
            });
          }
        }
        if (taken) STEPS_TAKEN.set(step.kind, (STEPS_TAKEN.get(step.kind) ?? 0) + 1);
        await settle();
        await expectTheRule();
      }
    } finally {
      window.ResizeObserver = original;
    }
  }
);
