import { afterEach, beforeEach, expect, test } from "bun:test";
import type { IssueSummary } from "@legion/contracts";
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
import { issueSummary } from "../../__tests__/issue-picks";
import { layRowsOut } from "../../__tests__/laid-out-rows";
import { answerRequests } from "../../__tests__/network";
import { whoAmIQuery } from "../../api/queries";
import { KeymapProvider } from "../../components/KeymapProvider";
import { IssuesAcrossPage } from "./IssuesAcrossPage";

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
  if (clientHeight === undefined) Reflect.deleteProperty(HTMLElement.prototype, "clientHeight");
  else Object.defineProperty(HTMLElement.prototype, "clientHeight", clientHeight);
});

function issue(key: string): IssueSummary {
  return { ...issueSummary, key, title: `Work ${key}`, rank: key, status: "todo", labels: [] };
}

function renderPage(items: IssueSummary[]) {
  const reads: string[] = [];
  answerRequests(
    http.get("/api/v2/issues", ({ request }) => {
      reads.push(new URL(request.url).search);
      return Response.json({ items, limit: 100, next: null, offset: 0, total: items.length });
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

const shownKeys = () =>
  Array.from(document.querySelectorAll("[data-issue-row]"), (row) =>
    row.getAttribute("data-issue-row")
  );

test("/issues reads the first page of open issues of every project in board order", async () => {
  const { reads } = renderPage([issue("BB-1"), issue("AA-2")]);
  expect(await screen.findByRole("table", { name: "Issues across projects" })).toBeTruthy();
  expect(screen.getByText(/^2 open issues in board order/)).toBeTruthy();
  expect(reads).toEqual(["?limit=100&offset=0&open=true&sort=rank"]);
  expect(shownKeys()).toEqual(["BB-1", "AA-2"]);
});

test.each([
  ["J", "K", 0, { after: "BB-1" }],
  ["K", "J", 2, { before: "CC-1" }],
] as const)(
  "Shift+%s sends the one neighbour the issue lands next to, and a refusal reads the list again",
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
      expect(
        await screen.findByText(
          "The list changed while you were moving this issue. It is read again; try again."
        )
      ).toHaveAttribute("role", "alert");
      await waitFor(() => expect(reads).toHaveLength(2));
      expect(shownKeys()).toEqual(original);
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
    await act(async () => {
      fireEvent.mouseDown(row, { button: 0, clientX: 10, clientY: 50 });
    });
    await act(async () => {
      fireEvent.mouseMove(document, { clientX: 10, clientY: 60 });
    });
    await act(async () => {
      fireEvent.mouseMove(document, { clientX: 10, clientY: 250 });
    });
    await act(async () => {
      fireEvent.mouseUp(document, { clientX: 10, clientY: 250 });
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
    await act(async () => {
      fireEvent.mouseDown(row, { button: 0, clientX: 10, clientY: 50 });
    });
    await act(async () => {
      fireEvent.mouseMove(document, { clientX: 10, clientY: 60 });
    });
    await act(async () => {
      fireEvent.mouseMove(document, { clientX: 10, clientY: 350 });
    });
    await act(async () => {
      fireEvent.mouseUp(document, { clientX: 10, clientY: 350 });
    });
    await waitFor(() => expect(client.isMutating()).toBe(0));
  } finally {
    restoreLayout();
  }
  expect(writes).toEqual([]);
  expect(reads).toHaveLength(1);
  expect(shownKeys()).toEqual(["AA-1", "BB-1", "CC-1"]);
});
