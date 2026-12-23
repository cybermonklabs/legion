import { afterEach, expect, spyOn } from "bun:test";
import type {
  ProjectCIJob,
  ProjectCIRun,
  ProjectPipelineResponse,
} from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { test } from "../../__tests__/unmounting-test";
import { api } from "../../api/client";
import { ProjectPipelineTab } from "./ProjectPipelineTab";

const DAYS = [
  "2026-12-16",
  "2026-12-17",
  "2026-12-18",
  "2026-12-19",
  "2026-12-20",
  "2026-12-21",
  "2026-12-22",
];

/** A served CI run row of the PR checks on acme/widgets, with `fields` over it. */
function run(fields: Partial<ProjectCIRun>): ProjectCIRun {
  return {
    project: "CORE",
    repository: "acme/widgets",
    workflow: "PR checks",
    event: "pull_request",
    period: "day",
    period_start: "2026-12-21",
    runs: 0,
    success: 0,
    failure: 0,
    cancelled: 0,
    success_rate: null,
    p50_minutes: null,
    p90_minutes: null,
    ...fields,
  };
}

/** A served job row of acme/widgets' PR checks, with `fields` over it. */
function job(fields: Partial<ProjectCIJob>): ProjectCIJob {
  return {
    project: "CORE",
    repository: "acme/widgets",
    workflow: "PR checks",
    job: "unit",
    results: 0,
    success: 0,
    failure: 0,
    cancelled: 0,
    p50_minutes: null,
    p90_minutes: null,
    last_failed_at: null,
    last_failed_run_id: null,
    ...fields,
  };
}

const CONFIGURED: ProjectPipelineResponse = {
  project: "CORE",
  days: DAYS,
  computed_at: "2026-12-22T06:00:00Z",
  telemetry: { state: "configured", note: null },
  // Each group served with a day row before its window row: the table puts the window row first.
  ci_runs: [
    run({ period_start: "2026-12-21", runs: 5, success: 4, failure: 1, success_rate: 0.8 }),
    run({
      period: "window",
      period_start: "2026-12-16",
      runs: 12,
      success: 10,
      failure: 1,
      cancelled: 1,
      success_rate: 0.9,
      p50_minutes: 11.04,
      p90_minutes: 19.96,
    }),
    run({
      repository: "acme/infra",
      workflow: "Deploy",
      event: "push",
      period: "window",
      period_start: "2026-12-16",
      runs: 2,
      success: 2,
      success_rate: 1,
    }),
    run({ period_start: "2026-12-22", runs: 7, success: 6, success_rate: 1, p50_minutes: 8 }),
  ],
  slowest_jobs: [
    job({ job: "e2e", results: 60, success: 58, failure: 2, p50_minutes: 22.5, p90_minutes: 31 }),
    job({ job: "unit", results: 80, success: 80, p50_minutes: 4.25, p90_minutes: null }),
  ],
  failing_jobs: [
    job({
      job: "e2e",
      results: 9,
      failure: 3,
      last_failed_at: "2026-12-22T05:40:00Z",
      last_failed_run_id: 987654321,
    }),
    job({ job: "lint", results: 4, failure: 1, last_failed_at: null, last_failed_run_id: null }),
  ],
  lead_times: [
    {
      project: "CORE",
      period: "day",
      period_start: "2026-12-22",
      merged: 1,
      p50_minutes: 50,
      p90_minutes: 50,
      max_minutes: 50,
    },
    {
      project: "CORE",
      period: "window",
      period_start: "2026-12-16",
      merged: 4,
      p50_minutes: 33.3,
      p90_minutes: 61.25,
      max_minutes: 70,
    },
  ],
};

let restores: (() => void)[] = [];
afterEach(() => {
  for (const restore of restores) restore();
  restores = [];
});

/** The tab of project CORE, its pipeline read answered with `answer`. */
function renderTab(answer: ProjectPipelineResponse) {
  const getProjectPipeline = spyOn(api, "getProjectPipeline").mockResolvedValue(answer);
  restores.push(() => getProjectPipeline.mockRestore());
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  restores.push(() => queryClient.clear());
  render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <ProjectPipelineTab project="CORE" />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return getProjectPipeline;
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

test("the tab names the seven days and draws each served table, a group's 7-day row before its days", async () => {
  const getProjectPipeline = renderTab(CONFIGURED);
  await screen.findByRole("table", { name: "CI runs" });
  expect(getProjectPipeline).toHaveBeenCalledWith("CORE");
  expect(
    screen.getByText(/^Days \(UTC\): 2026-12-16, 2026-12-17, .*, 2026-12-22 · /)
  ).toBeDefined();

  // The first row of each repository, workflow and event names them once for all its rows.
  expect(rowsOf("CI runs")).toEqual([
    [
      "acme/widgets",
      "PR checks",
      "pull_request",
      "7 days",
      "12",
      "10",
      "1",
      "1",
      "90%",
      "11.0",
      "20.0",
    ],
    ["2026-12-21", "5", "4", "1", "0", "80%", "—", "—"],
    ["2026-12-22", "7", "6", "0", "0", "100%", "8.0", "—"],
    ["acme/infra", "Deploy", "push", "7 days", "2", "2", "0", "0", "100%", "—", "—"],
  ]);
  expect(rowsOf("Slowest jobs")).toEqual([
    ["acme/widgets", "PR checks", "e2e", "60", "58", "2", "0", "22.5", "31.0"],
    ["acme/widgets", "PR checks", "unit", "80", "80", "0", "0", "4.3", "—"],
  ]);
  expect(rowsOf("Jobs that failed in the last 24 hours")).toEqual([
    [
      "acme/widgets",
      "PR checks",
      "e2e",
      "3",
      "9",
      new Date("2026-12-22T05:40:00Z").toLocaleString(),
    ],
    ["acme/widgets", "PR checks", "lint", "1", "4", "—"],
  ]);
  expect(rowsOf("Lead times")).toEqual([
    ["7 days", "4", "33.3", "61.3", "70.0"],
    ["2026-12-22", "1", "50.0", "50.0", "50.0"],
  ]);
});

test("a failing job links its last failed run on GitHub, and one with no run id links nothing", async () => {
  renderTab(CONFIGURED);
  const failing = await screen.findByRole("table", {
    name: "Jobs that failed in the last 24 hours",
  });
  expect(within(failing).getByRole("link", { name: "e2e" })).toHaveAttribute(
    "href",
    "https://github.com/acme/widgets/actions/runs/987654321"
  );
  expect(within(failing).getAllByRole("link")).toHaveLength(1);
  expect(within(failing).getByText("lint").closest("a")).toBeNull();
});

test("telemetry not configured is said where the numbers would be", async () => {
  renderTab({
    ...CONFIGURED,
    telemetry: { state: "not_configured", note: "telemetry not configured" },
    ci_runs: [],
    slowest_jobs: [],
    failing_jobs: [],
    lead_times: [],
  });
  expect(await screen.findByText("telemetry not configured")).toHaveAttribute("role", "status");
  expect(screen.queryByRole("table")).toBeNull();
});

test("a failed telemetry read shows the note Dispatch wrote", async () => {
  renderTab({
    ...CONFIGURED,
    telemetry: { state: "failed", note: "telemetry read failed: connection refused" },
    ci_runs: [],
    slowest_jobs: [],
    failing_jobs: [],
    lead_times: [],
  });
  expect(await screen.findByText("telemetry read failed: connection refused")).toHaveAttribute(
    "role",
    "alert"
  );
  expect(screen.queryByRole("table")).toBeNull();
});
