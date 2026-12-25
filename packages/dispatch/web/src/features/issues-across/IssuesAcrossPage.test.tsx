import { afterEach, expect, test } from "bun:test";
import { ISSUE_LABEL_MAX } from "@legion/contracts/dispatch-api-constants";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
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

function renderPage(address = "/issues"): string[] {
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
    }),
    http.get("/api/v1/projects", () =>
      Response.json([
        {
          key: "BB",
          name: "Beta",
          created_at: issue("BB-1").created_at,
          gated_steps: [],
          open_asks: 0,
          proven_sessions: false,
        },
      ])
    )
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  render(
    <MemoryRouter initialEntries={[address]}>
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

test.each([
  ["Triage", "view=triage", "status=triage"],
  ["Pinned", "view=pinned", "open=true&pinned=true"],
  ["project", "project=BB&project=AA", "open=true&project=AA&project=BB"],
  ["status", "status=todo&status=done", "status=done&status=todo"],
  ["priority", "priority=none&priority=1", "open=true&priority=1&priority=none"],
  ["label", "label=ship&label=review", "label=review&label=ship&open=true"],
  ["search", "q=Launch+report", "open=true&q=Launch+report"],
  ["Roots only", "roots=1", "open=true&roots=true"],
  ["direct Parent", "parent=AA-1", "open=true&parent=AA-1"],
])("the %s address is read by the server", async (_control, address, filters) => {
  window.localStorage.setItem(PREVIEW_KEY, "on");
  const reads = renderPage(`/issues?${address}`);
  const expected = new URLSearchParams(`limit=100&offset=0&sort=rank&${filters}`);
  await screen.findByRole("table", { name: "Issues across projects" });
  expect(reads).toHaveLength(1);
  const actual = new URLSearchParams(reads[0]);
  actual.sort();
  expected.sort();
  expect(String(actual)).toBe(String(expected));
  const noun = expected.has("status") ? "issues" : "open issues";
  expect(screen.getByText(`2 ${noun} in board order.`)).toBeVisible();
});

test("changing the shared controls sends fresh reads and replaces the hierarchy filter", async () => {
  const user = userEvent.setup();
  window.localStorage.setItem(PREVIEW_KEY, "on");
  const reads = renderPage();
  const verifyRead = async (filters: string) => {
    const expected = new URLSearchParams(`limit=100&offset=0&sort=rank&${filters}`);
    expected.sort();
    await waitFor(() => {
      const actual = new URLSearchParams(reads.at(-1));
      actual.sort();
      expect(String(actual)).toBe(String(expected));
    });
  };
  await screen.findByRole("table", { name: "Issues across projects" });
  const view = within(screen.getByRole("group", { name: "Issues view" }));
  await user.click(view.getByRole("button", { name: "Triage" }));
  await verifyRead("status=triage");
  await user.click(view.getByRole("button", { name: "Pinned" }));
  await verifyRead("open=true&pinned=true");
  await user.click(view.getByRole("button", { name: "All" }));
  await verifyRead("open=true");

  await user.click(screen.getByRole("button", { name: "Filter" }));
  const panel = within(await screen.findByRole("dialog", { name: "Filter" }));
  await user.click(panel.getByRole("button", { name: "Project" }));
  await user.click(await screen.findByRole("option", { name: "BB · Beta" }));
  await verifyRead("open=true&project=BB");
  await user.keyboard("{Escape}");
  await user.click(panel.getByRole("button", { name: "Status" }));
  await user.click(await screen.findByRole("option", { name: "Done" }));
  await verifyRead("project=BB&status=done");
  await user.keyboard("{Escape}");
  await user.click(panel.getByRole("button", { name: "Priority" }));
  await user.click(await screen.findByRole("option", { name: "No priority" }));
  await verifyRead("project=BB&status=done&priority=none");
  await user.keyboard("{Escape}");
  await user.click(panel.getByRole("button", { name: "Has label" }));
  await user.click(await screen.findByRole("combobox", { name: "Label name" }));
  await user.paste("reviewable");
  await user.click(await screen.findByRole("option", { name: 'Add label "reviewable"' }));
  await verifyRead("project=BB&status=done&priority=none&label=reviewable");
  await user.keyboard("{Escape}");

  await user.click(panel.getByRole("button", { name: "Roots only" }));
  await verifyRead("project=BB&status=done&priority=none&label=reviewable&roots=true");
  await user.click(panel.getByRole("searchbox", { name: "Parent" }));
  await user.paste("AA-1");
  await user.click(panel.getByRole("button", { name: "Set parent" }));
  await verifyRead("project=BB&status=done&priority=none&label=reviewable&parent=AA-1");

  await user.click(screen.getByRole("searchbox", { name: "Search issues" }));
  await user.paste("Launch report");
  await verifyRead(
    "project=BB&status=done&priority=none&label=reviewable&parent=AA-1&q=Launch+report"
  );
  expect(await screen.findByText("2 issues in board order.")).toBeVisible();
});

test.each(["Enter", "Space", "click"] as const)(
  "Triage keeps Status closed and focused on %s",
  async (input) => {
    const user = userEvent.setup();
    window.localStorage.setItem(PREVIEW_KEY, "on");
    const reads = renderPage("/issues?view=triage");
    await screen.findByText("2 issues in board order.");
    await user.click(screen.getByRole("button", { name: "Filter" }));
    const status = within(await screen.findByRole("dialog", { name: "Filter" })).getByRole(
      "button",
      { name: "Status" }
    );
    expect(status).toHaveAttribute("aria-disabled", "true");
    act(() => status.focus());
    if (input === "click") await user.click(status);
    else await user.keyboard(input === "Enter" ? "{Enter}" : " ");
    expect(status).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("listbox")).toBeNull();
    expect(status).toHaveFocus();
    expect(reads).toEqual(["?limit=100&offset=0&status=triage&sort=rank"]);
  }
);

test("an overlong typed label stays in the picker without narrowing the List", async () => {
  const user = userEvent.setup();
  const tooLong = "a".repeat(ISSUE_LABEL_MAX + 1);
  window.localStorage.setItem(PREVIEW_KEY, "on");
  const reads = renderPage();
  await screen.findByText("2 open issues in board order.");
  await user.click(screen.getByRole("button", { name: "Filter" }));
  const panel = within(await screen.findByRole("dialog", { name: "Filter" }));
  await user.click(panel.getByRole("button", { name: "Has label" }));
  const entry = await screen.findByRole("combobox", { name: "Label name" });
  await user.click(entry);
  await user.paste(tooLong);
  await user.keyboard("{Enter}");
  expect(reads).toEqual(["?limit=100&offset=0&open=true&sort=rank"]);
  expect(entry).toHaveValue(tooLong);
  expect(entry).toHaveAttribute("aria-invalid", "true");
  expect(screen.queryByRole("option", { name: `Add label "${tooLong}"` })).toBeNull();
});
