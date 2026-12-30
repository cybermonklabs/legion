import { afterEach, beforeEach, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  cleanup,
  // biome-ignore lint/style/noRestrictedImports: user-event cannot send the mouse moves that activate dnd-kit.
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";

import { layRowsOut } from "../../__tests__/laid-out-rows";
import { answerRequests } from "../../__tests__/network";
import { eventRefreshTargets } from "../../api/event-refresh";
import { whoAmIQuery } from "../../api/queries";
import { refreshQueries } from "../../api/query-refresh";
import type { DispatchEvent, Issue } from "../../api/types";
import { KeymapProvider } from "../shell/KeymapProvider";
import { userPreferenceStorageKey } from "../shell/userPreference";
import { issue } from "./issues-across-fixture";
import { IssuesAcrossPage } from "./IssuesAcrossPage";
import { listMoveCache } from "./list-move-cache";

const PREVIEW_KEY = userPreferenceStorageKey("alice", "issues.across");
const clientHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientHeight");

beforeEach(() => {
  Object.defineProperty(HTMLElement.prototype, "clientHeight", {
    configurable: true,
    get() {
      return this.dataset.testid === "issues-across-scroll" ? 600 : clientHeight?.get?.call(this);
    },
  });
});

afterEach(() => {
  cleanup();
  window.localStorage.removeItem(PREVIEW_KEY);
  if (clientHeight === undefined) Reflect.deleteProperty(HTMLElement.prototype, "clientHeight");
  else Object.defineProperty(HTMLElement.prototype, "clientHeight", clientHeight);
});

function renderPage(
  items = [issue("BB-1"), issue("AA-2")],
  holdReread?: Promise<void>,
  readPage?: (params: URLSearchParams) => Response | Promise<Response>
) {
  const reads: string[] = [];
  answerRequests(
    http.post("/api/v2/delivery-rank", () => Response.json({ order: [], stack_lending: [] })),
    http.get("/api/v2/issues", async ({ request }) => {
      const url = new URL(request.url);
      reads.push(url.search);
      if (readPage !== undefined) return readPage(url.searchParams);
      if (reads.length > 1 && holdReread !== undefined) await holdReread;
      return Response.json({
        items,
        limit: 100,
        offset: 0,
        total: items.length,
      });
    })
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  render(
    <MemoryRouter initialEntries={["/issues"]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <IssuesAcrossPage />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { client, reads };
}

test.each([
  ["J", "K", 0, "ISSUE_CHANGED", 409],
  ["K", "J", 2, "RANK_INPUT", 400],
] as const)(
  "Shift+%s writes the two rank neighbours and restores the focused row on refusal",
  async (direction, pastEdge, from, code, status) => {
    const user = userEvent.setup();
    const moving = { ...issue("AA-1"), last_seq: 17 };
    const items = [issue("BB-1"), issue("BB-2")];
    items.splice(from, 0, moving);
    const original = items.map(({ key }) => key);
    const answer = Promise.withResolvers<void>();
    const reread = Promise.withResolvers<void>();
    const writes: unknown[] = [];
    answerRequests(
      http.patch("/api/v1/issues/AA-1", async ({ request }) => {
        writes.push(await request.json());
        await answer.promise;
        return Response.json({ code, error: "The issue rank changed" }, { status });
      })
    );
    window.localStorage.setItem(PREVIEW_KEY, "on");
    const { reads } = renderPage(items, reread.promise);
    const table = await screen.findByRole("table", { name: "Issues across projects" });
    const keys = () =>
      Array.from(table.querySelectorAll("[data-issue-row]"), (row) =>
        row.getAttribute("data-issue-row")
      );
    const row = () => screen.getByRole("row", { name: "AA-1 Work AA-1" });
    expect(keys()).toEqual(original);
    act(() => row().focus());
    expect(row()).toHaveFocus();
    try {
      await user.keyboard(`{Shift>}${pastEdge}{/Shift}`);
      expect(keys()).toEqual(original);
      expect(writes).toEqual([]);
      await user.keyboard(`{Shift>}${direction}{/Shift}`);
      await waitFor(
        () =>
          expect(writes).toEqual([
            { expected_sequence: 17, rank: { after: "BB-1", before: "BB-2" } },
          ]),
        { timeout: 1500 }
      );
      expect(keys()).toEqual(["BB-1", "AA-1", "BB-2"]);
      expect(row()).toHaveFocus();
      await act(async () => answer.resolve());
      expect(
        await screen.findByText("The list changed while you were moving this issue. Try again.")
      ).toHaveAttribute("role", "alert");
      await waitFor(() => expect(reads).toHaveLength(2));
      expect(keys()).toEqual(original);
      expect(row()).toHaveFocus();
    } finally {
      await act(async () => {
        answer.resolve();
        reread.resolve();
      });
    }
  }
);

test.each([
  {
    where: "within page one",
    moving: "AA-1",
    renamed: "BB-1",
    cursor: "page-two",
    optimistic: ["AA-2", "AA-1", "BB-1", "BB-2", "CC-1", "CC-2"],
    overlaps: false,
    rank: { after: "AA-2", before: "BB-1" },
  },
  {
    where: "from page one to page two",
    moving: "AA-2",
    renamed: "CC-1",
    cursor: "page-three",
    overlaps: false,
    optimistic: ["AA-1", "BB-1", "AA-2", "BB-2", "CC-1", "CC-2"],
    rank: { after: "BB-1", before: "BB-2" },
  },
  {
    where: "from page one to page two while page two changes",
    moving: "AA-2",
    renamed: "BB-2",
    cursor: "page-two",
    overlaps: true,
    optimistic: ["AA-1", "BB-1", "AA-2", "BB-2", "CC-1", "CC-2"],
    rank: { after: "BB-1", before: "BB-2" },
  },
])("a refused move $where rolls back after a live page refresh", async (scenario) => {
  const user = userEvent.setup();
  const cursors = [null, "page-two", "page-three"];
  const pages = [
    [issue("AA-1"), issue("AA-2")],
    [issue("BB-1"), issue("BB-2")],
    [issue("CC-1"), issue("CC-2")],
  ];
  const original = ["AA-1", "AA-2", "BB-1", "BB-2", "CC-1", "CC-2"];
  const renamed = { ...issue(scenario.renamed), title: "New title", last_seq: 17 };
  const reads: (string | null)[] = [];
  const writes: unknown[] = [];
  const refusal = Promise.withResolvers<void>();
  const reread = Promise.withResolvers<void>();
  answerRequests(
    http.patch(`/api/v1/issues/${scenario.moving}`, async ({ request }) => {
      writes.push(await request.json());
      await refusal.promise;
      return Response.json({ code: "ISSUE_CHANGED", error: "Rank was refused" }, { status: 409 });
    })
  );
  window.localStorage.setItem(PREVIEW_KEY, "on");
  const { client } = renderPage(undefined, undefined, async (params) => {
    const cursor = params.get("cursor");
    const page = cursors.indexOf(cursor);
    const fullReread = cursor === null && reads.includes(null);
    reads.push(cursor);
    if (fullReread) await reread.promise;
    const items =
      reads.length > cursors.length
        ? pages[page]?.map((item) => (item.key === renamed.key ? renamed : item))
        : pages[page];
    return Response.json({
      items,
      limit: 100,
      offset: 0,
      total: 6,
      next_cursor: cursors[page + 1] ?? null,
    });
  });
  try {
    const table = await screen.findByRole("table", { name: "Issues across projects" });
    const keys = () =>
      Array.from(table.querySelectorAll("[data-issue-row]"), (row) =>
        row.getAttribute("data-issue-row")
      );
    await waitFor(() => expect(keys()).toEqual(original));
    expect(reads).toEqual(cursors);
    const row = screen.getByRole("row", { name: `${scenario.moving} Work ${scenario.moving}` });
    act(() => row.focus());
    await user.keyboard("{Shift>}J{/Shift}");
    await waitFor(() => expect(writes).toEqual([{ expected_sequence: 2, rank: scenario.rank }]));
    expect(keys()).toEqual([...scenario.optimistic]);

    const project = renamed.key.slice(0, 2);
    const incoming: DispatchEvent = {
      actor: { kind: "user", id: "bob" },
      created_at: renamed.updated_at,
      id: 17,
      issue_key: renamed.key,
      notify: false,
      payload: {
        ...renamed,
        ancestors: [],
        changed: ["title"],
        external_links: [],
        number: 1,
        project,
      },
      project,
      seq: 17,
      type: "issue.updated",
    };
    act(() => refreshQueries(client, eventRefreshTargets(incoming, "alice")));
    const newTitle = `${renamed.key} New title`;
    if (scenario.overlaps) {
      await waitFor(() => {
        expect(reads[3]).toBe(scenario.cursor);
        expect(client.isFetching({ queryKey: ["issues-page-live"] })).toBe(0);
      });
    } else {
      expect(await screen.findByRole("row", { name: newTitle })).toBeVisible();
      expect(reads).toEqual([...cursors, scenario.cursor]);
    }
    expect(keys()).toEqual([...scenario.optimistic]);

    await act(async () => refusal.resolve());
    expect(
      await screen.findByText("The list changed while you were moving this issue. Try again.")
    ).toHaveAttribute("role", "alert");
    await waitFor(() => expect(reads.slice(0, 5)).toEqual([...cursors, scenario.cursor, null]));
    expect(keys()).toEqual(original);
    if (scenario.overlaps) {
      await act(async () => reread.resolve());
      expect(await screen.findByRole("row", { name: newTitle })).toBeVisible();
    } else {
      expect(screen.getByRole("row", { name: newTitle })).toBeVisible();
    }
    expect(row).toHaveFocus();
  } finally {
    await act(async () => {
      refusal.resolve();
      reread.resolve();
    });
  }
});

test.each([
  ["on the last row moves the issue", 250, true],
  ["below every row leaves the order alone", 350, false],
] as const)("dropping %s", async (_name, dropY, moves) => {
  const moving = issue("AA-1");
  const items = [moving, issue("BB-1"), issue("BB-2")];
  const writes: unknown[] = [];
  const posted = Promise.withResolvers<void>();
  answerRequests(
    http.patch("/api/v1/issues/AA-1", async ({ request }) => {
      writes.push(await request.json());
      if (moves) await posted.promise;
      const moved = {
        ...moving,
        decisions_artifact_id: "decisions",
        external_links: [],
        last_seq: 3,
        number: 1,
        plan_artifact_id: "plan",
        project: "AA",
        rank: "z",
        verification_artifact_id: "verification",
      } satisfies Issue;
      items.shift();
      items.push(moved);
      return Response.json(moved);
    })
  );
  window.localStorage.setItem(PREVIEW_KEY, "on");
  const restoreLayout = layRowsOut("[data-issue-row]", 0);
  const { client, reads } = renderPage(items);
  try {
    const row = await screen.findByRole("row", { name: "AA-1 Work AA-1" });
    act(() => row.focus());
    expect(row).toHaveFocus();
    await act(async () => {
      fireEvent.mouseDown(row, { button: 0, clientX: 10, clientY: 50 });
    });
    await act(async () => {
      fireEvent.mouseMove(document, { clientX: 10, clientY: 60 });
    });
    await act(async () => {
      fireEvent.mouseMove(document, { clientX: 10, clientY: dropY });
    });
    await act(async () => {
      fireEvent.mouseUp(document, { clientX: 10, clientY: dropY });
    });
    if (!moves) {
      await waitFor(() => expect(client.isMutating()).toBe(0));
      expect(writes).toEqual([]);
      expect(reads).toHaveLength(1);
      expect(
        Array.from(document.querySelectorAll("[data-issue-row]"), (row) =>
          row.getAttribute("data-issue-row")
        )
      ).toEqual(["AA-1", "BB-1", "BB-2"]);
      return;
    }
    await waitFor(
      () => expect(writes).toEqual([{ expected_sequence: 2, rank: { after: "BB-2" } }]),
      { timeout: 1500 }
    );
    expect(document.querySelectorAll("[data-issue-row]")[2]).toBe(row);
    expect(row).toHaveFocus();
  } finally {
    restoreLayout();
    await act(async () => posted.resolve());
  }
  await waitFor(() => expect(reads).toHaveLength(2));
  expect(document.querySelectorAll("[data-issue-row]")[2]).toHaveAttribute(
    "data-issue-row",
    "AA-1"
  );
});

test("placing and restoring a move across offsets keeps page lengths and displays each key once", () => {
  const first = issue("AA-1");
  const repeated = issue("BB-1");
  const newer = { ...repeated, last_seq: 8 };
  const third = issue("BB-2");
  const last = issue("CC-1");
  const snapshot = {
    pageParams: [0, 3],
    pages: [
      { items: [first, repeated, third], limit: 3, offset: 0, total: 5 },
      { items: [newer, last], limit: 3, offset: 3, total: 5 },
    ],
  };
  const client = new QueryClient();
  const issuesAcrossKey = ["issues-across", "alice", "open-rank"] as const;
  client.setQueryData(issuesAcrossKey, snapshot);
  const cache = listMoveCache(client, issuesAcrossKey);
  expect(cache.rows(snapshot)).toEqual([first, newer, third, last]);

  cache.place(snapshot, [newer, third, last, first]);
  const placed = cache.read();
  if (placed === undefined) throw new Error("Expected cached pages after placement");
  expect(cache.rows(placed).map(({ key }) => key)).toEqual(["BB-1", "BB-2", "CC-1", "AA-1"]);
  expect(placed.pages.map((page) => [page.offset, page.items?.length])).toEqual([
    [0, 3],
    [3, 2],
  ]);
  expect(placed.pageParams).toEqual([0, 3]);

  cache.restore(snapshot);
  const restored = cache.read();
  if (restored === undefined) throw new Error("Expected cached pages after rollback");
  expect(restored).toEqual(snapshot);
  expect(cache.rows(restored).map(({ key }) => key)).toEqual(["AA-1", "BB-1", "BB-2", "CC-1"]);
});

test("a late move refusal cannot reinstate a list removed on sign-out", () => {
  const client = new QueryClient();
  const first = issue("AA-1");
  const second = issue("BB-1");
  const key = ["issues-across", "alice", "open-rank"] as const;
  const snapshot = {
    pageParams: [0],
    pages: [{ items: [first, second], limit: 100, offset: 0, total: 2 }],
  };
  client.setQueryData(key, snapshot);
  const cache = listMoveCache(client, key);
  expect(cache.read()).toEqual(snapshot);
  cache.place(snapshot, [second, first]);
  expect(cache.read()?.pages[0]?.items?.map(({ key }) => key)).toEqual(["BB-1", "AA-1"]);
  client.removeQueries({ queryKey: key });
  cache.restore(snapshot);
  expect(cache.read()).toBeUndefined();
});

test("a refused move cannot restore a snapshot after the list was reset and read again", () => {
  const client = new QueryClient();
  const key = ["issues-across", "alice", "open-rank"] as const;
  const hidden = issue("AA-1");
  const visible = issue("BB-1");
  const before = {
    pageParams: [0],
    pages: [{ items: [hidden, visible], limit: 100, offset: 0, total: 2 }],
  };
  client.setQueryData(key, before);
  const cache = listMoveCache(client, key);
  cache.place(before, [visible, hidden]);
  expect(cache.read()?.pages[0]?.items?.map(({ key }) => key)).toEqual(["BB-1", "AA-1"]);

  void client.resetQueries({ queryKey: key });
  client.setQueryData(key, {
    pageParams: [0],
    pages: [{ items: [visible], limit: 100, offset: 0, total: 1 }],
  });
  cache.restore(before);
  expect(cache.read()?.pages[0]?.items?.map(({ key }) => key)).toEqual(["BB-1"]);
});
