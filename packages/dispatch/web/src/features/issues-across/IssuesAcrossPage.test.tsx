import { afterEach, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";

import { answerRequests } from "../../__tests__/network";
import { whoAmIQuery } from "../../api/queries";
import type { IssueSummary } from "../../api/types";
import { userPreferenceStorageKey } from "../shell/userPreference";
import { IssuesAcrossPage } from "./IssuesAcrossPage";

const PREVIEW_KEY = userPreferenceStorageKey("alice", "issues.across");

afterEach(() => {
  cleanup();
  window.localStorage.removeItem(PREVIEW_KEY);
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

function renderPage(): string[] {
  const reads: string[] = [];
  answerRequests(
    http.get("/api/v2/issues", ({ request }) => {
      reads.push(new URL(request.url).search);
      return Response.json({
        items: [issue("BB-1"), issue("AA-2")],
        limit: 100,
        offset: 0,
        total: 2,
      });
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
  return reads;
}

test("with the Issues across projects preview off, /issues is not found and reads no issues", async () => {
  const reads = renderPage();
  expect(await screen.findByRole("heading", { name: "Page not found" })).toBeTruthy();
  expect(reads).toEqual([]);
});

test("with the preview on, /issues reads the first page of open issues in board order", async () => {
  window.localStorage.setItem(PREVIEW_KEY, "on");
  const reads = renderPage();
  expect(await screen.findByRole("table", { name: "Issues across projects" })).toBeTruthy();
  expect(screen.getByText("2 open issues in board order.")).toBeTruthy();
  expect(reads).toEqual(["?limit=100&offset=0&open=true&sort=rank"]);
  expect(screen.queryByRole("heading", { name: "Page not found" })).toBeNull();
});

test("leaving the Issues page drops its loaded pages, so returning reads one page", async () => {
  window.localStorage.setItem(PREVIEW_KEY, "on");
  const reads: string[] = [];
  const items = Array.from({ length: 101 }, (_, index) => issue(`AA-${index + 1}`));
  answerRequests(
    http.get("/api/v2/issues", ({ request }) => {
      const query = new URL(request.url);
      reads.push(query.search);
      const offset = Number(query.searchParams.get("offset"));
      return Response.json({
        items: items.slice(offset, offset + 100),
        limit: 100,
        offset,
        total: items.length,
      });
    })
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const mount = () =>
    render(
      <MemoryRouter initialEntries={["/issues"]}>
        <QueryClientProvider client={client}>
          <IssuesAcrossPage />
        </QueryClientProvider>
      </MemoryRouter>
    );
  const first = mount();
  expect(await screen.findByText("Showing 100 of 101 open issues in board order.")).toBeTruthy();
  await userEvent.setup().click(screen.getByRole("button", { name: "Show more" }));
  expect(await screen.findByText("101 open issues in board order.")).toBeTruthy();
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(reads).toEqual([
    "?limit=100&offset=0&open=true&sort=rank",
    "?limit=100&offset=100&open=true&sort=rank",
  ]);

  first.unmount();
  cleanup();
  // Nothing of the two loaded pages survives the reader leaving.
  expect(client.getQueryData(["issues-across", "alice", "open-rank"])).toBeUndefined();
  reads.length = 0;
  mount();
  expect(await screen.findByText("Showing 100 of 101 open issues in board order.")).toBeTruthy();
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(reads).toEqual(["?limit=100&offset=0&open=true&sort=rank"]);
});
