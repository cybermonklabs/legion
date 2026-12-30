import { afterEach, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { Suspense } from "react";
import { MemoryRouter } from "react-router-dom";

import { answerRequests } from "../../__tests__/network";
import { whoAmIQuery } from "../../api/queries";
import type { IssueSummary } from "../../api/types";
import { ROUTES } from "../../route-data";
import { ROUTE_COMPONENTS } from "../../route-table";
import { userPreferenceStorageKey } from "../shell/userPreference";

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

function visitIssues(client: QueryClient) {
  const route = ROUTES.find(({ id }) => id === "issues");
  if (route === undefined) throw new Error("/issues is missing from the route registry");
  const Page = ROUTE_COMPONENTS.issues;
  return render(
    <MemoryRouter initialEntries={["/issues"]}>
      <QueryClientProvider client={client}>
        <Suspense fallback={null}>
          <Page route={route} />
        </Suspense>
      </QueryClientProvider>
    </MemoryRouter>
  );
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
  visitIssues(client);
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

test("returning to /issues after reading three pages rereads only the first page", async () => {
  window.localStorage.setItem(PREVIEW_KEY, "on");
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const offsets: number[] = [];
  answerRequests(
    http.get("/api/v2/issues", ({ request }) => {
      const offset = Number(new URL(request.url).searchParams.get("offset"));
      offsets.push(offset);
      return Response.json({
        items: Array.from({ length: 100 }, (_, index) => issue(`AA-${offset + index + 1}`)),
        limit: 100,
        offset,
        total: 300,
      });
    })
  );
  const user = userEvent.setup();
  const first = visitIssues(client);
  for (const shown of [100, 200]) {
    await screen.findByText(`Showing ${shown} of 300 open issues in board order.`);
    await user.click(screen.getByRole("button", { name: "Show more" }));
  }
  await screen.findByText("300 open issues in board order.");
  expect(offsets).toEqual([0, 100, 200]);
  first.unmount();
  offsets.length = 0;

  const second = visitIssues(client);
  try {
    await waitFor(() => {
      expect(offsets.length).toBeGreaterThan(0);
      expect(client.isFetching({ queryKey: ["issues-across"] })).toBe(0);
    });
    expect(offsets).toEqual([0]);
  } finally {
    second.unmount();
    client.clear();
  }
});
