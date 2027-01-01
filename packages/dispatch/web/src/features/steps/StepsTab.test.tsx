import { expect, spyOn, test } from "bun:test";
import type { IssueSteps } from "@legion/contracts";
import { screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { renderWithQueries } from "../../__tests__/query-provider";
import { requestsNaming, titleLookupsStarted } from "../../__tests__/requests-naming";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api } from "../../api/client";
import { PlanTab } from "../plan/PlanTab";
import { defaultRuns, stepRecord as record } from "./step-record-fixture";

function renderTab(read: () => Promise<IssueSteps>) {
  const listSteps = spyOn(api, "listSteps").mockImplementation(read);
  const view = renderWithQueries(
    <MemoryRouter initialEntries={["/issues/CORE-1/steps"]}>
      <PlanTab artifact={undefined} issueKey="CORE-1" />
    </MemoryRouter>
  );
  return {
    listSteps,
    restore: () => {
      view.unmount();
      listSteps.mockRestore();
    },
  };
}

function bodyRows(table: HTMLElement): string[][] {
  return within(table)
    .getAllByRole("row")
    .slice(1)
    .map((row) =>
      within(row)
        .getAllByRole("cell")
        .map((cell) => cell.textContent ?? "")
    );
}

test("the Steps tab draws each task's runs as a table, a running run as running", async () => {
  const tab = renderTab(async () => ({
    issue: "CORE-1",
    tasks: [
      {
        document: null,
        needs: null,
        steps: [
          defaultRuns.implement1,
          defaultRuns.review1,
          defaultRuns.implement2,
          defaultRuns.merge1,
        ],
        task: "default",
      },
    ],
  }));

  try {
    const table = await screen.findByRole("table", { name: "Steps of task default" });
    expect(screen.getByRole("heading", { name: "Task default" })).toBeDefined();
    expect(
      within(table)
        .getAllByRole("columnheader")
        .map((header) => header.textContent)
    ).toEqual([
      "Step",
      "Role",
      "Type",
      "Agent",
      "Last model",
      "Attempt",
      "Started",
      "Ended",
      "Result",
      "Set model",
      "Answered by",
      "Commits",
    ]);
    const rows = bodyRows(table);
    expect(rows.map((cells) => [cells[0], cells[1], cells[5], cells[8]])).toEqual([
      ["2", "implementer", "1", "passed"],
      ["4", "reviewer", "1", "failed, returned to step 2"],
      ["2", "implementer", "2", "running"],
      ["Merge", "merger", "1", "passed"],
    ]);
    expect(rows[2]?.[4]).toBe("—");
    expect(rows[2]?.[7]).toBe("—");
    expect([rows[3]?.[2], rows[3]?.[3], rows[3]?.[4], rows[3]?.[6]]).toEqual(["—", "—", "—", "—"]);
    expect(
      [...table.querySelectorAll("tbody tr:first-child time")].map((time) =>
        time.getAttribute("datetime")
      )
    ).toEqual(["2026-11-16T09:00:00Z", "2026-11-16T09:40:00Z"]);
    expect(tab.listSteps).toHaveBeenCalledWith("CORE-1");
  } finally {
    tab.restore();
  }
});

test("the Steps tab reads starting for a run with no agent yet, and names the run that makes the plan", async () => {
  const taken = { agent: "", ended_at: null, model: "", result: "" } as const;
  const tab = renderTab(async () => ({
    issue: "CORE-1",
    tasks: [
      {
        document: null,
        needs: null,
        steps: [
          record({
            ...taken,
            generation: 0,
            id: "plan-1",
            role: "planner",
            step: 1,
            task: "@plan",
            type: "",
          }),
        ],
        task: "@plan",
      },
      {
        document: null,
        needs: null,
        steps: [
          record({ agent: "", id: "ended", model: "", result: "stopped" }),
          record({ ...taken, attempt: 2, id: "taken" }),
        ],
        task: "default",
      },
    ],
  }));

  try {
    const plan = await screen.findByRole("table", { name: "Steps of the plan" });
    const agentAndState = (table: HTMLElement) =>
      bodyRows(table).map((cells) => [cells[1], cells[3], cells[8], cells[10]]);
    expect(agentAndState(plan)).toEqual([["planner", "No agent yet", "starting", "—"]]);
    expect(agentAndState(screen.getByRole("table", { name: "Steps of task default" }))).toEqual([
      ["implementer", "—", "stopped", "unknown"],
      ["implementer", "No agent yet", "starting", "—"],
    ]);
    expect(screen.getByRole("region", { name: "The plan" }).contains(plan)).toBe(true);
    expect(screen.getAllByRole("heading").map((heading) => heading.textContent)).toEqual([
      "The plan",
      "Task default",
    ]);
    expect(document.body.textContent).not.toContain("@plan");
  } finally {
    tab.restore();
  }
});

test("Steps links each attempt to its recorded session even when the agent names match", async () => {
  const tab = renderTab(async () => ({
    conversation_sessions: ["omp:original-actor", "omp:replacement-actor"],
    issue: "CORE-1",
    tasks: [
      {
        document: null,
        needs: null,
        steps: [
          record({ id: "original", agent: "parser-worker", session: "omp:original-actor" }),
          record({
            id: "replacement",
            agent: "parser-worker",
            attempt: 2,
            session: "omp:replacement-actor",
          }),
          record({ id: "unavailable", agent: "parser-worker", attempt: 3, session: "omp:missing" }),
          record({ id: "legacy", agent: "parser-worker", attempt: 4, session: "worker/one" }),
        ],
        task: "default",
      },
    ],
  }));
  try {
    const table = await screen.findByRole("table", { name: "Steps of task default" });
    const [, original, replacement, unavailable, legacy] = within(table).getAllByRole("row");
    if (!original || !replacement || !unavailable || !legacy) {
      throw new Error("Expected four attempt rows");
    }
    expect(within(original).getByRole("link", { name: "parser-worker" })).toHaveAttribute(
      "href",
      "/agents/omp%3Aoriginal-actor/live"
    );
    expect(within(replacement).getByRole("link", { name: "parser-worker" })).toHaveAttribute(
      "href",
      "/agents/omp%3Areplacement-actor/live"
    );
    expect(within(unavailable).getByText("parser-worker")).toBeInTheDocument();
    expect(within(unavailable).queryByRole("link")).not.toBeInTheDocument();
    expect(within(legacy).getByText("parser-worker")).toHaveAttribute("title", "worker/one");
    expect(within(legacy).queryByRole("link")).not.toBeInTheDocument();
  } finally {
    tab.restore();
  }
});

test("Steps draws a run whose conversation the reader cannot open as text, and sends no request with its session", async () => {
  const unavailable = "omp:unavailable-run";
  const fetches = spyOn(globalThis, "fetch");
  const tab = renderTab(async () => ({
    conversation_sessions: ["omp:readable-run"],
    issue: "CORE-1",
    tasks: [
      {
        document: null,
        needs: null,
        steps: [
          record({ id: "readable", agent: "parser-worker", session: "omp:readable-run" }),
          record({ id: "unavailable", agent: "parser-worker", attempt: 2, session: unavailable }),
        ],
        task: "default",
      },
    ],
  }));
  try {
    const table = await screen.findByRole("table", { name: "Steps of task default" });
    const [, readable, hidden] = within(table).getAllByRole("row");
    if (!readable || !hidden) throw new Error("Expected two attempt rows");
    expect(within(readable).getByRole("link", { name: "parser-worker" })).toHaveAttribute(
      "href",
      "/agents/omp%3Areadable-run/live"
    );
    await titleLookupsStarted();
    expect(requestsNaming(fetches.mock.calls, unavailable)).toEqual([]);
    expect(within(hidden).queryByRole("link")).not.toBeInTheDocument();
    expect(within(hidden).getByText("parser-worker")).toHaveAttribute("title", unavailable);
  } finally {
    tab.restore();
    fetches.mockRestore();
  }
});

test.each([".", ".."])(
  "Steps leaves a run whose recorded session is %s as plain text, as no agent page has that path",
  async (session) => {
    const tab = renderTab(async () => ({
      conversation_sessions: ["omp:named"],
      issue: "CORE-1",
      tasks: [
        {
          document: null,
          needs: null,
          steps: [
            record({ id: "dots", agent: "parser-worker", session }),
            record({ id: "named", agent: "parser-worker", attempt: 2, session: "omp:named" }),
          ],
          task: "default",
        },
      ],
    }));
    try {
      const table = await screen.findByRole("table", { name: "Steps of task default" });
      const [, dots, named] = within(table).getAllByRole("row");
      if (!dots || !named) throw new Error("Expected two attempt rows");
      expect(within(dots).getByText("parser-worker")).toHaveAttribute("title", session);
      expect(within(dots).queryByRole("link")).not.toBeInTheDocument();
      expect(within(named).getByRole("link", { name: "parser-worker" })).toHaveAttribute(
        "href",
        "/agents/omp%3Anamed/live"
      );
    } finally {
      tab.restore();
    }
  }
);

test("the Steps tab names each run's last model, its set model and the models that answered", async () => {
  const tab = renderTab(async () => ({
    issue: "CORE-1",
    tasks: [
      {
        document: null,
        needs: null,
        steps: [
          record({ id: "last-model-only", model: "X" }),
          record({ ended_at: null, id: "running", model: "", result: "" }),
          record({ attempt: 2, id: "no-counts", model: "A", set_model: "A" }),
          record({
            answers: [
              { calls: 41, model: "A" },
              { calls: 3, model: "B" },
            ],
            attempt: 3,
            id: "counts",
            model: "A",
            set_model: "A",
          }),
          record({ answers: [], attempt: 4, id: "no-call", model: "", set_model: "A" }),
        ],
        task: "default",
      },
    ],
  }));

  try {
    const table = await screen.findByRole("table", { name: "Steps of task default" });
    const rows = bodyRows(table);
    expect(rows.map((cells) => [cells[4], cells[9], cells[10]])).toEqual([
      ["X", "—", "unknown"],
      ["—", "—", "running"],
      ["A", "A", "unknown"],
      ["A", "A", "A=41(93%),B=3(7%)"],
      ["—", "A", "none"],
    ]);
  } finally {
    tab.restore();
  }
});

const HEAD_X = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678";
const HEAD_Y = "b2c3d4e5f60718293a4b5c6d7e8f9012345678a1";

test("the Steps tab draws each run's commits, and marks a fix with the check it fixes", async () => {
  const tab = renderTab(async () => ({
    issue: "CORE-1",
    tasks: [
      {
        document: null,
        needs: null,
        steps: [
          defaultRuns.implement1,
          record({
            attempt: 2,
            end_commit: HEAD_Y,
            fix_check: "k-ci",
            id: "fix-1",
            start_commit: HEAD_X,
          }),
          record({
            attempt: 3,
            ended_at: null,
            id: "implement-3",
            result: "",
            start_commit: HEAD_Y,
          }),
        ],
        task: "default",
      },
    ],
  }));

  try {
    const table = await screen.findByRole("table", { name: "Steps of task default" });
    const rows = bodyRows(table);
    expect(rows.map((cells) => [cells[0], cells[11]])).toEqual([
      ["2", "—"],
      ["2Fix of k-ci", "a1b2c3d4e5..b2c3d4e5f6"],
      ["2", "b2c3d4e5f6..—"],
    ]);
    expect(within(table).getByText("Fix of k-ci")).toBeDefined();
    expect(within(table).getAllByText(/^Fix of /u)).toHaveLength(1);
    expect(within(table).getByTitle(`${HEAD_X}..${HEAD_Y}`)).toBeDefined();
  } finally {
    tab.restore();
  }
});

test("the Steps tab draws each of two tasks as its own table, with its own runs", async () => {
  const tab = renderTab(async () => ({
    issue: "CORE-1",
    tasks: [
      {
        document: null,
        needs: null,
        steps: [
          record({ id: "docs-implement-1", task: "docs" }),
          record({
            attempt: 2,
            id: "docs-review-1",
            result: "stopped",
            role: "reviewer",
            step: 3,
            task: "docs",
            type: "review",
          }),
        ],
        task: "docs",
      },
      {
        document: null,
        needs: null,
        steps: [record({ id: "default-plan-1", role: "planner", step: 1, type: "plan" })],
        task: "default",
      },
    ],
  }));

  try {
    const tables = await screen.findAllByRole("table");
    expect(tables.map((table) => table.getAttribute("aria-label"))).toEqual([
      "Steps of task docs",
      "Steps of task default",
    ]);
    expect(screen.getAllByRole("heading").map((heading) => heading.textContent)).toEqual([
      "Task docs",
      "Task default",
    ]);
    expect(
      tables.map((table) =>
        bodyRows(table).map((cells) => [cells[0], cells[1], cells[2], cells[5], cells[8]])
      )
    ).toEqual([
      [
        ["2", "implementer", "implementation", "1", "passed"],
        ["3", "reviewer", "review", "2", "stopped"],
      ],
      [["1", "planner", "plan", "1", "passed"]],
    ]);
  } finally {
    tab.restore();
  }
});

test("the Steps tab shows the variant of the issue above its tasks, and none where none is named", async () => {
  const drawn = renderTab(async () => ({
    issue: "CORE-1",
    tasks: [
      {
        document: null,
        needs: null,
        steps: [
          record({ experiment: "planning", id: "implement-1", variant: "b" }),
          record({
            experiment: "planning",
            id: "review-1",
            role: "reviewer",
            step: 3,
            variant: "b",
          }),
        ],
        task: "default",
      },
    ],
  }));
  try {
    const line = await screen.findByText("Experiment planning: variant b");
    const table = screen.getByRole("table");
    expect(line.compareDocumentPosition(table) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(screen.getAllByText(/^Experiment /)).toHaveLength(1);
  } finally {
    drawn.restore();
  }

  const plain = renderTab(async () => ({
    issue: "CORE-1",
    tasks: [
      { document: null, needs: null, steps: [record({ id: "implement-1" })], task: "default" },
    ],
  }));
  try {
    await screen.findByRole("table");
    expect(screen.queryByText(/^Experiment /)).toBeNull();
  } finally {
    plain.restore();
  }
});

test("the Steps tab shows each run's own start and end, as a clock and calendar read them", async () => {
  const tab = renderTab(async () => ({
    issue: "CORE-1",
    tasks: [
      {
        document: null,
        needs: null,
        steps: [
          record({
            ended_at: new Date(2026, 10, 17, 14, 40).toISOString(),
            id: "implement-1",
            started_at: new Date(2026, 10, 16, 9, 5).toISOString(),
          }),
        ],
        task: "default",
      },
    ],
  }));
  try {
    const table = await screen.findByRole("table", { name: "Steps of task default" });
    const [cells] = bodyRows(table);
    expect(cells?.[6]).toMatch(/\b16\b.*\b0?9:05\b/u);
    expect(cells?.[7]).toMatch(/\b17\b.*\b(?:14|0?2):40\b/u);
  } finally {
    tab.restore();
  }
});

test("the Steps tab draws each step of the plan with its state, and each task's needs", async () => {
  const tab = renderTab(async () => ({
    issue: "CORE-1",
    tasks: [
      {
        document: null,
        needs: [],
        planned: [
          { name: "implementer", state: "running", step: 1 },
          { name: "reviewer", state: "not started", step: 2 },
        ],
        steps: [record({ ended_at: null, id: "a-1", result: "", step: 1, task: "a" })],
        task: "a",
      },
      {
        document: null,
        needs: ["a"],
        planned: [{ name: "tester", state: "not started", step: 1 }],
        steps: [],
        task: "b",
      },
      {
        document: null,
        needs: null,
        planned: [{ name: "tester", state: "not started", step: 1 }],
        steps: [],
        task: "c",
      },
    ],
  }));
  try {
    const planned = await screen.findByRole("list", { name: "Planned steps of task a" });
    expect(
      within(planned)
        .getAllByRole("listitem")
        .map((item) => item.textContent)
    ).toEqual(["1 implementer running", "2 reviewer not started"]);
    expect(
      bodyRows(screen.getByRole("table", { name: "Steps of task a" })).map((row) => row[0])
    ).toEqual(["1"]);

    const b = screen.getByRole("region", { name: "Task b" });
    expect(within(b).getByText("Needs a")).toBeDefined();
    expect(
      within(within(b).getByRole("list", { name: "Planned steps of task b" }))
        .getAllByRole("listitem")
        .map((item) => item.textContent)
    ).toEqual(["1 tester not started"]);
    expect(within(b).queryByRole("table")).toBeNull();
    expect(within(b).getByText("No step of task b has run yet.")).toBeDefined();
    expect(within(screen.getByRole("region", { name: "Task a" })).queryByText(/^Needs/)).toBeNull();
    expect(
      within(screen.getByRole("region", { name: "Task c" })).getByText("Needs not recorded")
    ).toBeDefined();
  } finally {
    tab.restore();
  }
});

test("a legacy Steps address shows the Other task runs empty state when there are no runs", async () => {
  const tab = renderTab(async () => ({ issue: "CORE-1", tasks: [] }));
  try {
    const empty = await screen.findByRole("region", { name: "Other task runs empty state" });
    expect(empty.textContent).toBe("No runs for tasks without a Plan card.");
    expect(screen.queryByRole("table")).toBeNull();
  } finally {
    tab.restore();
  }
});

test("the Steps tab says what failed when the read fails, and reads again on Retry", async () => {
  await onFakeClock(async () => {
    const user = userOnFakeClock();
    let answer: () => Promise<IssueSteps> = async () => {
      throw new ApiError(503, { code: "DATABASE_BUSY", error: "the database is busy" });
    };
    const tab = renderTab(() => answer());
    try {
      await tick(0);
      const alert = screen.getByRole("alert");
      expect(alert.textContent).toContain(
        "Couldn't load the steps of CORE-1: the database is busy"
      );
      expect(screen.queryByRole("region", { name: "Other task runs empty state" })).toBeNull();

      answer = async () => ({
        issue: "CORE-1",
        tasks: [
          { document: null, needs: null, steps: [record({ id: "implement-1" })], task: "default" },
        ],
      });
      await user.click(within(alert).getByRole("button", { name: "Retry" }));
      await tick(0);
      expect(screen.getByRole("table", { name: "Steps of task default" })).toBeDefined();
      expect(tab.listSteps).toHaveBeenCalledTimes(2);
    } finally {
      tab.restore();
    }
  });
});
