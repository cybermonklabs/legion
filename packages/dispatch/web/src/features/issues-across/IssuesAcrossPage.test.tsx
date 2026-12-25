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
import { whoAmIQuery } from "../../api/queries";
import type { Issue, IssueSummary } from "../../api/types";
import { KeymapProvider } from "../shell/KeymapProvider";
import { userPreferenceStorageKey } from "../shell/userPreference";
import { IssuesAcrossPage } from "./IssuesAcrossPage";
import { issuesAcrossKey, listMoveCache } from "./list-move-cache";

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

function issue(key: string): IssueSummary {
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
    components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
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
    created_by: { kind: "user", id: "alice" },
    created_at: "2026-09-10T00:00:00Z",
    updated_at: "2026-09-10T00:00:00Z",
    closed_at: null,
  };
}

function renderPage(items = [issue("BB-1"), issue("AA-2")], holdReread?: Promise<void>) {
  const reads: string[] = [];
  answerRequests(
    http.get("/api/v2/issues", async ({ request }) => {
      reads.push(new URL(request.url).search);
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

test("with the Issues across projects preview off, /issues is not found and reads no issues", async () => {
  const { reads } = renderPage();
  expect(await screen.findByRole("heading", { name: "Page not found" })).toBeTruthy();
  expect(reads).toEqual([]);
});

test("with the preview on, /issues reads the first page of open issues in board order", async () => {
  window.localStorage.setItem(PREVIEW_KEY, "on");
  const { reads } = renderPage();
  expect(await screen.findByRole("table", { name: "Issues across projects" })).toBeTruthy();
  expect(screen.getByText("2 open issues in board order.")).toBeTruthy();
  expect(reads).toEqual(["?limit=100&offset=0&open=true&sort=rank"]);
  expect(screen.queryByRole("heading", { name: "Page not found" })).toBeNull();
});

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
  client.setQueryData(issuesAcrossKey, snapshot);
  const cache = listMoveCache(client);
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
