import { expect, spyOn, test } from "bun:test";
import type { DispatchEvent, IssueSteps } from "@legion/contracts";
import { focusManager, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { DispatchQueryClient, queryRetry, queryRetryDelay } from "../../api/query-client";
import { refreshQueries } from "../../api/query-refresh";
import { PlanTab } from "../plan/PlanTab";
import { stepRecord } from "./step-record-fixture";

const NO_STEPS: IssueSteps = { issue: "CORE-1", tasks: [] };

const released: DispatchEvent = {
  actor: { id: "legion-daemon:CORE", kind: "session" },
  created_at: "2026-11-16T09:40:00Z",
  id: 12,
  issue_key: "CORE-1",
  notify: false,
  payload: {
    claim: null,
    key: "CORE-1",
    previous_claim: {
      actor: { id: "legion-core-core-1-implementer", kind: "session" },
      at: "2026-11-16T09:00:00Z",
    },
    reason: "released",
    repo: null,
    resolved_repo: null,
    status: "in_progress",
  },
  project: "CORE",
  seq: 4,
  type: "issue.released",
};

function renderLiveTab(
  read: () => IssueSteps | Promise<IssueSteps>,
  shown = true,
  path = "/issues/CORE-1/steps"
) {
  const fetchedAt: number[] = [];
  const listSteps = spyOn(api, "listSteps").mockImplementation(async () => {
    fetchedAt.push(Date.now());
    return read();
  });
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: queryRetry, retryDelay: queryRetryDelay } },
  });
  const tab = (active: boolean) => (
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <PlanTab active={active} artifact={undefined} issueKey="CORE-1" />
      </MemoryRouter>
    </QueryClientProvider>
  );
  const view = render(tab(shown));
  return {
    deliver: (event: DispatchEvent = released) =>
      act(() => refreshQueries(client, eventRefreshTargets(event))),
    deliverAll: () => act(() => refreshQueries(client)),
    fetchedAt,
    listSteps,
    restore: () => {
      view.unmount();
      client.clear();
      listSteps.mockRestore();
    },
    show: (active: boolean) => view.rerender(tab(active)),
  };
}

function columnsReading(text: string): string[] {
  const table = screen.getByRole("table", { name: "Steps of task default" });
  const headers = within(table)
    .getAllByRole("columnheader")
    .map((header) => header.textContent ?? "");
  return within(table)
    .getAllByRole("row")
    .slice(1)
    .flatMap((row) =>
      within(row)
        .getAllByRole("cell")
        .flatMap((cell, index) => (cell.textContent === text ? [headers[index] ?? ""] : []))
    );
}

test("an event of the issue redraws the Steps tab's rows with what the records now hold", async () => {
  await onFakeClock(async () => {
    let answer: IssueSteps = {
      issue: "CORE-1",
      tasks: [
        {
          document: null,
          needs: null,
          steps: [stepRecord({ ended_at: null, id: "implement-1", result: "" })],
          task: "default",
        },
      ],
    };
    const tab = renderLiveTab(() => answer);
    try {
      await tick(0);
      expect(screen.getByRole("table", { name: "Steps of task default" })).toBeDefined();
      expect(columnsReading("running")).toEqual(["Result", "Answered by"]);

      answer = {
        issue: "CORE-1",
        tasks: [
          {
            document: null,
            needs: null,
            steps: [stepRecord({ id: "implement-1" })],
            task: "default",
          },
        ],
      };
      tab.deliver();
      await tick(1_500);
      expect(screen.getByRole("cell", { name: "passed" })).toBeDefined();
      expect(screen.queryByRole("cell", { name: "running" })).toBeNull();
      expect(tab.listSteps).toHaveBeenCalledTimes(2);
    } finally {
      tab.restore();
    }
  });
});

test("an external claim plan write refreshes an open Plan tab", async () => {
  await onFakeClock(async () => {
    let answer = NO_STEPS;
    const tab = renderLiveTab(() => answer, true, "/issues/CORE-1/plan");
    const changed: DispatchEvent = {
      ...released,
      actor: { id: "ordinary-holder", kind: "session" },
      payload: {},
      type: "issue.claim_plan_changed",
    };
    const claim = (version: number, name: string): IssueSteps => ({
      issue: "CORE-1",
      tasks: [],
      claim_tasks: [
        {
          claim_plan: { id: "d1143036-08ea-4c92-9882-94cc688fda8f", version },
          document: null,
          needs: [],
          planned: [{ name, state: "not started", step: 1 }],
          steps: [],
          task: "default",
        },
      ],
    });
    try {
      await tick(301_000, 1_000);
      expect(tab.listSteps).toHaveBeenCalledTimes(1);
      expect(screen.queryByRole("region", { name: "Claim plan" })).toBeNull();

      answer = claim(1, "reviewer");
      tab.deliver(changed);
      await tick(0);
      expect(screen.queryByText("reviewer")).not.toBeNull();

      await tick(301_000, 1_000);
      answer = claim(2, "tester");
      tab.deliver(changed);
      await tick(0);
      expect(screen.queryByText("tester")).not.toBeNull();
      expect(screen.queryByText("reviewer")).toBeNull();
    } finally {
      tab.restore();
    }
  });
});

test("a claim step event updates the live Plan with its saved state and time", async () => {
  await onFakeClock(async () => {
    const ended = "2027-01-02T04:58:45Z";
    const task = {
      claim_plan: { id: "d1143036-08ea-4c92-9882-94cc688fda8f", version: 1 },
      document: null,
      needs: [],
      planned: [{ name: "tester", state: "not started" as const, step: 1 }],
      steps: [],
      task: "prepare",
    };
    const step = {
      step: 1,
      name: "tester",
      state: "done" as const,
      started_at: null,
      ended_at: ended,
    };
    let answer: IssueSteps = { issue: "CORE-1", tasks: [task] };
    const tab = renderLiveTab(() => answer);
    try {
      await tick(301_000, 1_000);
      const plan = () => within(screen.getByRole("region", { name: "Claim plan" }));
      expect(plan().getByText("not started")).toBeInTheDocument();
      answer = { issue: "CORE-1", tasks: [{ ...task, claim_steps: [step] }] };
      tab.deliver({
        ...released,
        actor: { id: "ordinary-holder", kind: "session" },
        payload: { task: "prepare", step, unfinished_needs: [] },
        type: "issue.claim_step_changed",
      });
      await tick(0);
      expect(plan().getByText("done")).toBeInTheDocument();
      expect(plan().queryByText("not started")).toBeNull();
      expect(plan().queryByText(/Started/u)).toBeNull();
      const times = screen.getByRole("region", { name: "Claim plan" }).querySelectorAll("time");
      expect([...times].map((time) => time.dateTime)).toEqual([ended]);
    } finally {
      tab.restore();
    }
  });
});

test("the Plan shows claim dependencies beside the outline and keeps earlier runs in history", async () => {
  await onFakeClock(async () => {
    const claim_plan = { id: "d1143036-08ea-4c92-9882-94cc688fda8f", version: 1 };
    const tab = renderLiveTab(
      () => ({
        issue: "CORE-1",
        tasks: [
          {
            claim_plan,
            document: null,
            needs: [],
            planned: [{ name: "reviewer", state: "not started", step: 1 }],
            steps: [],
            task: "default",
          },
          {
            claim_plan,
            document: null,
            needs: ["default"],
            planned: [{ name: "tester", state: "not started", step: 1 }],
            steps: [],
            task: "check",
          },
          {
            document: null,
            needs: null,
            steps: [stepRecord({ id: "old-run", role: "acceptance", task: "default" })],
            task: "default",
          },
        ],
      }),
      true,
      "/issues/CORE-1/plan"
    );
    try {
      await tick(0);
      const plan = within(screen.getByRole("region", { name: "Claim plan" }));
      expect(plan.getByRole("heading", { name: "default" })).toBeDefined();
      expect(plan.getByText("Needs default")).toBeDefined();
      expect(plan.getByText("reviewer")).toBeDefined();
      expect(plan.queryByText("acceptance")).toBeNull();
      expect(screen.queryByRole("region", { name: "Plan empty state" })).toBeNull();

      await userOnFakeClock().click(screen.getByRole("button", { name: "Steps and runs" }));
      await tick(0);
      const earlier = screen.getByRole("table", { name: "Steps of task default" });
      expect(within(earlier).getByText("acceptance")).toBeDefined();
    } finally {
      tab.restore();
    }
  });
});

test("a record written 30 seconds after its event shows with no other event and no reload", async () => {
  await onFakeClock(async () => {
    let answer = NO_STEPS;
    const tab = renderLiveTab(() => answer);
    try {
      await tick(301_000, 1_000);
      tab.deliver();
      await tick(0);
      expect(screen.getByRole("region", { name: "Other task runs empty state" })).toBeDefined();

      await tick(30_000, 1_000);
      answer = {
        issue: "CORE-1",
        tasks: [
          { document: null, needs: null, steps: [stepRecord({ id: "late-run" })], task: "default" },
        ],
      };
      await tick(14_000, 1_000);
      expect(screen.queryByRole("table")).toBeNull();
      await tick(1_000);
      expect(screen.getByRole("table", { name: "Steps of task default" })).toBeDefined();
      expect(screen.getByRole("cell", { name: "passed" })).toBeDefined();
    } finally {
      tab.restore();
    }
  });
});

test("one event with nothing new makes seven reads in ten minutes and none after the 300th second", async () => {
  await onFakeClock(async () => {
    const tab = renderLiveTab(() => NO_STEPS);
    try {
      await tick(301_000, 1_000);
      const before = tab.listSteps.mock.calls.length;
      const start = Date.now();
      tab.deliver();
      await tick(300_000, 1_000);
      expect(tab.fetchedAt.slice(before).map((at) => at - start)).toEqual([
        0, 2_000, 5_000, 15_000, 45_000, 120_000, 300_000,
      ]);
      await tick(300_000, 1_000);
      expect(tab.listSteps).toHaveBeenCalledTimes(before + 7);
    } finally {
      tab.restore();
    }
  });
});

test("a refresh of the whole cache, as after a gap in the feed, starts a catch-up", async () => {
  await onFakeClock(async () => {
    const tab = renderLiveTab(() => NO_STEPS);
    try {
      await tick(301_000, 1_000);
      const before = tab.listSteps.mock.calls.length;
      const start = Date.now();
      tab.deliverAll();
      await tick(300_000, 1_000);
      expect(tab.fetchedAt.slice(before).map((at) => at - start)).toEqual([
        0, 2_000, 5_000, 15_000, 45_000, 120_000, 300_000,
      ]);
    } finally {
      tab.restore();
    }
  });
});

test("a second event during a catch-up stops the first list and runs its own whole", async () => {
  await onFakeClock(async () => {
    const tab = renderLiveTab(() => NO_STEPS);
    try {
      await tick(301_000, 1_000);
      const before = tab.listSteps.mock.calls.length;
      const firstAt = Date.now();
      tab.deliver();
      await tick(8_000, 1_000);
      const secondAt = Date.now();
      tab.deliver();
      await tick(600_000, 1_000);
      const reads = tab.fetchedAt.slice(before);
      expect(reads.filter((at) => at < secondAt).map((at) => at - firstAt)).toEqual([
        0, 2_000, 5_000,
      ]);
      expect(reads.filter((at) => at >= secondAt).map((at) => at - secondAt)).toEqual([
        0, 2_000, 5_000, 15_000, 45_000, 120_000, 300_000,
      ]);
    } finally {
      tab.restore();
    }
  });
});

test("a tab not shown and a hidden page read nothing, and each catches up once shown", async () => {
  await onFakeClock(async () => {
    const tab = renderLiveTab(() => NO_STEPS, false);
    try {
      await tick(0);
      tab.deliver();
      await tick(600_000, 1_000);
      expect(tab.listSteps).not.toHaveBeenCalled();

      tab.show(true);
      const shownAt = Date.now();
      await tick(600_000, 1_000);
      expect(tab.fetchedAt.map((at) => at - shownAt)).toEqual([
        0, 2_000, 5_000, 15_000, 45_000, 120_000, 300_000,
      ]);

      tab.deliver();
      await tick(3_000, 1_000);
      const beforeHiding = tab.listSteps.mock.calls.length;
      act(() => focusManager.setFocused(false));
      tab.deliver();
      await tick(600_000, 1_000);
      expect(tab.listSteps).toHaveBeenCalledTimes(beforeHiding);

      act(() => focusManager.setFocused(true));
      const visibleAt = Date.now();
      await tick(600_000, 1_000);
      expect(tab.fetchedAt.slice(beforeHiding).map((at) => at - visibleAt)).toEqual([
        0, 2_000, 5_000, 15_000, 45_000, 120_000, 300_000,
      ]);
    } finally {
      tab.restore();
      focusManager.setFocused(undefined);
    }
  });
});

test("a catch-up read that fails after one that answered keeps the rows, under the failure and Retry", async () => {
  await onFakeClock(async () => {
    const user = userOnFakeClock();
    let failing = false;
    const tab = renderLiveTab(() => {
      if (failing) {
        throw new ApiError(503, { code: "DATABASE_BUSY", error: "the database is busy" });
      }
      return {
        issue: "CORE-1",
        tasks: [
          {
            document: null,
            needs: null,
            steps: [stepRecord({ id: "implement-1" })],
            task: "default",
          },
        ],
      };
    });
    const rowsUnderFailure = () => {
      const alert = screen.getByRole("alert");
      expect(alert.textContent).toContain(
        "Couldn't load the steps of CORE-1: the database is busy"
      );
      const table = screen.getByRole("table", { name: "Steps of task default" });
      expect(within(table).getByRole("cell", { name: "passed" })).toBeDefined();
      expect(alert.compareDocumentPosition(table) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
      return alert;
    };
    try {
      await tick(0);
      expect(screen.getByRole("table", { name: "Steps of task default" })).toBeDefined();

      failing = true;
      await tick(2_000, 1_000);
      expect(tab.listSteps).toHaveBeenCalledTimes(2);
      rowsUnderFailure();
      failing = false;
      await tick(3_000, 1_000);
      expect(tab.listSteps).toHaveBeenCalledTimes(3);
      expect(screen.queryByRole("alert")).toBeNull();
      expect(screen.getByRole("table", { name: "Steps of task default" })).toBeDefined();

      failing = true;
      await tick(295_000, 1_000);
      expect(tab.listSteps).toHaveBeenCalledTimes(7);
      await tick(3_600_000, 60_000);
      expect(tab.listSteps).toHaveBeenCalledTimes(7);
      const alert = rowsUnderFailure();

      failing = false;
      await user.click(within(alert).getByRole("button", { name: "Retry" }));
      await tick(0);
      expect(tab.listSteps).toHaveBeenCalledTimes(8);
      expect(screen.queryByRole("alert")).toBeNull();
      expect(screen.getByRole("table", { name: "Steps of task default" })).toBeDefined();
    } finally {
      tab.restore();
    }
  });
});
