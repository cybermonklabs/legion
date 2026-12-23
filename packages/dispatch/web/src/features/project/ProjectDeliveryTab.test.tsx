import { afterEach, expect, spyOn } from "bun:test";
import type { ProjectDeliveryResponse } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { pickIn } from "../../__tests__/issue-picks";
import { test } from "../../__tests__/unmounting-test";
import { ApiError, api } from "../../api/client";
import { ProjectDeliveryTab } from "./ProjectDeliveryTab";

const DAY_MS = 24 * 60 * 60 * 1000;

const CONFIGURED: ProjectDeliveryResponse = {
  project: "CORE",
  window: { from: "2026-12-15T06:00:00Z", to: "2026-12-22T06:00:00Z" },
  computed_at: "2026-12-22T06:00:00Z",
  telemetry: { state: "configured", note: null },
  // Served with a day row before the window row: the table puts the window row first.
  lead_times: [
    {
      project: "CORE",
      period: "day",
      period_start: "2026-12-20",
      merged: 2,
      p50_minutes: 12.345,
      p90_minutes: 30,
      max_minutes: 41.06,
    },
    {
      project: "CORE",
      period: "window",
      period_start: "2026-12-15",
      merged: 3,
      p50_minutes: 15,
      p90_minutes: null,
      max_minutes: 41.06,
    },
    {
      project: "CORE",
      period: "day",
      period_start: "2026-12-21",
      merged: 1,
      p50_minutes: null,
      p90_minutes: null,
      max_minutes: null,
    },
  ],
  ci_runs: [
    {
      project: "CORE",
      repository: "acme/widgets",
      workflow: "PR checks",
      event: "pull_request",
      period: "window",
      period_start: "2026-12-15",
      runs: 40,
      success: 35,
      failure: 4,
      cancelled: 1,
      success_rate: 0.875,
      p50_minutes: 9.96,
      p90_minutes: 21.04,
    },
    {
      project: "CORE",
      repository: "acme/infra",
      workflow: "Deploy",
      event: "push",
      period: "window",
      period_start: "2026-12-15",
      runs: 0,
      success: 0,
      failure: 0,
      cancelled: 0,
      success_rate: null,
      p50_minutes: null,
      p90_minutes: null,
    },
  ],
};

let restores: (() => void)[] = [];
afterEach(() => {
  for (const restore of restores) restore();
  restores = [];
});

/** The tab of project CORE, its delivery read answered by `answer`. */
function renderTab(answer: () => Promise<ProjectDeliveryResponse>) {
  const getProjectDelivery = spyOn(api, "getProjectDelivery").mockImplementation(answer);
  restores.push(() => getProjectDelivery.mockRestore());
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  restores.push(() => queryClient.clear());
  render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <ProjectDeliveryTab project="CORE" />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return getProjectDelivery;
}

/** Each body row of the table named `name`, as the text of its cells. */
function rowsOf(name: string): (string | null)[][] {
  return within(screen.getByRole("table", { name }))
    .getAllByRole("row")
    .slice(1)
    .map((row) =>
      within(row)
        .getAllByRole("cell")
        .map((cell) => cell.textContent)
    );
}

test("the tab asks for the last 7 days and draws the served lead times, window row first, and CI runs as served", async () => {
  const getProjectDelivery = renderTab(() => Promise.resolve(CONFIGURED));
  await screen.findByRole("table", { name: "Lead times" });

  expect(getProjectDelivery).toHaveBeenCalledTimes(1);
  const [project, window] = getProjectDelivery.mock.calls[0] ?? [];
  expect(project).toBe("CORE");
  if (window === undefined) throw new Error("the tab sent no window");
  expect(Date.parse(window.to) - Date.parse(window.from)).toBe(7 * DAY_MS);

  expect(rowsOf("Lead times")).toEqual([
    ["Window", "3", "15.0", "—", "41.1"],
    ["2026-12-20", "2", "12.3", "30.0", "41.1"],
    ["2026-12-21", "1", "—", "—", "—"],
  ]);
  expect(rowsOf("CI runs")).toEqual([
    ["acme/widgets", "PR checks", "pull_request", "40", "35", "4", "1", "87.5%", "10.0", "21.0"],
    ["acme/infra", "Deploy", "push", "0", "0", "0", "0", "—", "—", "—"],
  ]);
});

test("a window picked from the Window list is asked for in its own read", async () => {
  const user = userEvent.setup();
  const getProjectDelivery = renderTab(() => Promise.resolve(CONFIGURED));
  await screen.findByRole("table", { name: "Lead times" });

  await pickIn(user, () => screen.getByLabelText("Window"), "Last 28 days");
  await waitFor(() => expect(getProjectDelivery).toHaveBeenCalledTimes(2));
  const window = getProjectDelivery.mock.calls[1]?.[1];
  if (window === undefined) throw new Error("the tab sent no window");
  expect(Date.parse(window.to) - Date.parse(window.from)).toBe(28 * DAY_MS);
});

test("telemetry not configured is said where the numbers would be", async () => {
  renderTab(() =>
    Promise.resolve({
      ...CONFIGURED,
      telemetry: { state: "not_configured", note: "telemetry not configured" },
      lead_times: [],
      ci_runs: [],
    })
  );
  expect(await screen.findByText("telemetry not configured")).toHaveAttribute("role", "status");
  expect(screen.queryByRole("table")).toBeNull();
});

test("a failed telemetry read shows the note Dispatch wrote", async () => {
  renderTab(() =>
    Promise.resolve({
      ...CONFIGURED,
      telemetry: { state: "failed", note: "telemetry read failed: connection refused" },
      lead_times: [],
      ci_runs: [],
    })
  );
  expect(await screen.findByText("telemetry read failed: connection refused")).toHaveAttribute(
    "role",
    "alert"
  );
  expect(screen.queryByRole("table")).toBeNull();
});

test("a failed read offers Retry, which draws the answer", async () => {
  const user = userEvent.setup();
  let attempts = 0;
  renderTab(() => {
    attempts += 1;
    return attempts === 1
      ? Promise.reject(new ApiError(500, { code: "INTERNAL" }))
      : Promise.resolve(CONFIGURED);
  });
  expect(
    await screen.findByText("Could not load this project's delivery numbers.")
  ).toBeInTheDocument();
  await user.click(screen.getByRole("button", { name: "Retry" }));
  expect(await screen.findByRole("table", { name: "Lead times" })).toBeInTheDocument();
  expect(screen.queryByText("Could not load this project's delivery numbers.")).toBeNull();
});
