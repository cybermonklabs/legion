import { expect, spyOn, test } from "bun:test";
import type { VerifiedCloseRecord, VerifiedCloseState } from "@legion/contracts/dispatch-api-v2";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { renderWithQueries } from "../../__tests__/query-provider";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api } from "../../api/client";
import type { IssueSteps } from "../../api/types";
import { PlanTab } from "../plan/PlanTab";
import { appClient, refocus, restoreWindowFocus } from "../issue-page/window-focus-fixture";
import { defaultRuns, stepRecord as record } from "./step-record-fixture";
import { VerifiedClose } from "./VerifiedClose";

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

const CLOSE_PATH = "/api/v2/issues/CORE-1/close";
const refusedClose = {
  issue: "CORE-1",
  request_id: "820185a5-584d-46f0-844e-139e39416886",
  expected_revision: 10,
  actor: { kind: "session", id: "close-request-author" },
  outcome: "refused",
  code: "CLOSE_CHECK_FAILED",
  reason: "The earlier check failed.",
  revision: 11,
  answered_at: "2026-11-16T12:00:00Z",
} satisfies VerifiedCloseRecord;

function renderCloseTab(answer: Response, steps: IssueSteps = { issue: "CORE-1", tasks: [] }) {
  const reads: string[] = [];
  const service: typeof fetch = Object.assign(
    async (input: Parameters<typeof fetch>[0]) => {
      const path = new URL(String(input), "https://dispatch.test").pathname;
      reads.push(path);
      if (path === "/api/v1/issues/CORE-1/steps") {
        return Response.json(steps);
      }
      if (path === CLOSE_PATH) return answer.clone();
      throw new Error(`Unexpected request ${path}`);
    },
    { preconnect: fetch.preconnect }
  );
  const fetched = spyOn(globalThis, "fetch").mockImplementation(service);
  const view = renderWithQueries(
    <MemoryRouter initialEntries={["/issues/CORE-1/steps"]}>
      <PlanTab artifact={undefined} issueKey="CORE-1" />
    </MemoryRouter>
  );
  return {
    ...view,
    reads,
    restore: () => {
      view.unmount();
      fetched.mockRestore();
    },
  };
}

test("verified close shows current blockers separately from an earlier refusal in Steps", async () => {
  const tab = renderCloseTab(
    Response.json({
      issue: "CORE-1",
      revision: 12,
      state: "open",
      disposition: null,
      blockers: [
        { rule: "CLOSE_CHILD_OPEN", keys: ["CORE-7"], count: 2, private_key: "HIDDEN-9" },
        { rule: "CLOSE_CHECK_PENDING", keys: [], count: 1 },
      ],
      request: { ...refusedClose, private_reason: "Private explanation" },
    })
  );
  try {
    const close = await screen.findByRole("region", { name: "Verified close" });
    const blockers = within(close).getByRole("region", { name: "Current blockers" });
    expect(within(blockers).getByText(/CLOSE_CHILD_OPEN.*2.*CORE-7/u)).toBeVisible();
    expect(within(blockers).getByText(/CLOSE_CHECK_PENDING.*1/u)).toBeVisible();
    expect(within(blockers).queryByText(/CLOSE_CHECK_FAILED/u)).toBeNull();
    const request = within(close).getByRole("region", { name: "Latest close request" });
    expect(request).toHaveTextContent("Refused");
    expect(request).toHaveTextContent("close-request-author");
    expect(request).toHaveTextContent(refusedClose.request_id);
    expect(request).toHaveTextContent("Revision 11");
    expect(request).toHaveTextContent("CLOSE_CHECK_FAILED");
    expect(request).toHaveTextContent("The earlier check failed.");
    expect(request.querySelector("time")?.getAttribute("datetime")).toBe(refusedClose.answered_at);
    expect(close).not.toHaveTextContent(/Private explanation|HIDDEN-9/u);
    expect(tab.reads).toEqual(["/api/v1/issues/CORE-1/steps", CLOSE_PATH]);
  } finally {
    tab.restore();
  }
});

test("returning to an open Steps card rereads a close refusal at the same issue revision", async () => {
  const client = appClient();
  const answer: Omit<VerifiedCloseState, "request"> = {
    issue: "CORE-1",
    state: "open",
    disposition: null,
    revision: 12,
    blockers: [{ rule: "CLOSE_CHECK_FAILED", keys: ["production"], count: 1 }],
  };
  let request = refusedClose;
  const closeRead = spyOn(api, "getVerifiedClose").mockImplementation(async () => ({
    ...answer,
    request,
  }));
  const view = render(
    <QueryClientProvider client={client}>
      <VerifiedClose issueKey="CORE-1" />
    </QueryClientProvider>
  );
  try {
    await screen.findByText(request.request_id);
    request = {
      ...request,
      request_id: "7a74e0f7-0b74-4beb-b7ef-b588468e5b9a",
      reason: "Production verification still has a failed result.",
    };
    expect(closeRead).toHaveBeenCalledTimes(1);
    expect(screen.queryByText(request.request_id)).toBeNull();
    await act(() => refocus(client));
    await screen.findByText(request.request_id);
    expect(screen.getByText(request.reason)).toBeVisible();
    expect(closeRead).toHaveBeenCalledTimes(2);
  } finally {
    view.unmount();
    restoreWindowFocus();
    closeRead.mockRestore();
  }
});

test.each([
  ["verified", "Closed with verification"],
  ["ordinary", "Closed without verification"],
] as const)("verified close in Steps distinguishes %s closure", async (disposition, label) => {
  const tab = renderCloseTab(
    Response.json({
      issue: "CORE-1",
      revision: 12,
      state: "closed",
      disposition,
      blockers: [],
      request:
        disposition === "verified"
          ? { ...refusedClose, outcome: "closed", code: null, reason: "", revision: 12 }
          : null,
    })
  );
  try {
    const close = await screen.findByRole("region", { name: "Verified close" });
    expect(within(close).getByText(label)).toBeVisible();
    expect(within(close).queryByText(/CLOSE_CHECK_FAILED|The earlier check failed/u)).toBeNull();
    if (disposition === "verified") {
      expect(within(close).getByRole("region", { name: "Latest close request" })).toHaveTextContent(
        "Accepted"
      );
    }
  } finally {
    tab.restore();
  }
});

test("verified close in Steps keeps legacy steps when the server has no close route", async () => {
  await onFakeClock(async () => {
    const tab = renderCloseTab(
      Response.json({ code: "NO_ROUTE", error: `no route for GET ${CLOSE_PATH}` }, { status: 404 })
    );
    try {
      await tick(10_000);
      expect(screen.getByText("No runs for tasks without a Plan card.")).toBeVisible();
      expect(tab.reads).toContain(CLOSE_PATH);
      expect(screen.queryByRole("region", { name: "Verified close" })).toBeNull();
      expect(screen.queryByText("Verified close is unavailable.")).toBeNull();
    } finally {
      tab.restore();
    }
  });
});

test("verified close in Steps reports an unavailable read alongside the original steps", async () => {
  const tab = renderCloseTab(Response.json({ code: "UNAVAILABLE" }, { status: 503 }), {
    issue: "CORE-1",
    tasks: [
      { task: "default", needs: null, document: null, steps: [record({ id: "retained-step" })] },
    ],
  });
  try {
    expect(await screen.findByText("Verified close is unavailable.")).toBeVisible();
    expect(screen.getByRole("table", { name: "Steps of task default" })).toBeVisible();
    expect(screen.queryByText(/Closed (with|without) verification/u)).toBeNull();
  } finally {
    tab.restore();
  }
});

test.each(["standing", "delivered", "older server"] as const)(
  "the Steps tab shows canonical Steps references, recorded task readiness and launch observations (%s)",
  async (readiness) => {
    const delivered = readiness === "delivered";
    const readinessFields =
      readiness === "older server"
        ? {}
        : { work_ready: true, awaiting_delivery: readiness === "standing" };
    const planModel = "anthropic/planned-model";
    const executionModel = "openai/observed-model";
    const endedAt = "2026-11-16T09:30:00Z";
    const launchFacts =
      readiness === "older server" ? {} : { execution_model: executionModel, ended_at: endedAt };
    const unknownLaunch = { execution_model: null, ended_at: null };
    const definition = {
      id: "join",
      role: "joiner",
      type: "joining",
      model: planModel,
      guidance: { skills: "", docs: "" },
      role_prompt: null,
    };
    const historical = {
      id: "receipt-old",
      issue: "CORE-1",
      run: "attempt-old",
      launch: 1,
      session: "session-old-author",
      summary: "Late evidence from the old checkout",
      status: "historical" as const,
      verdict: "pass",
      body: "",
      recorded_at: "2026-11-16T09:31:00Z",
    };
    const standing = {
      id: "receipt-now",
      issue: "CORE-1",
      run: "attempt-now",
      launch: 1,
      session: "session-new-author",
      summary: "Joined the corrected work",
      status: "accepted" as const,
      verdict: "pass",
      body: "",
    };
    const fixLog = {
      source: "attempt-old",
      fix: "attempt-now",
      round: "round-now",
      job_name: null,
      repository: "acme/widgets",
      head: HEAD_X,
      check: "ci / test",
      serial: 2,
      log_url: "https://github.com/acme/widgets/actions/runs/20/job/42",
    };
    const earlierLog = {
      ...fixLog,
      source: "attempt-first",
      fix: "attempt-old",
      round: "round-old",
      head: HEAD_Y,
      serial: 1,
      log_url: "https://github.com/acme/widgets/actions/runs/10/job/21",
    };
    const unsafeHead = "e".repeat(40);
    const nullHead = "d".repeat(40);
    const unsafeLog = {
      ...fixLog,
      head: unsafeHead,
      check: "ci / lint",
      serial: 3,
      log_url: "javascript:alert(1)",
    };
    const noLog = { ...fixLog, head: nullHead, check: "ci / no log", serial: 4, log_url: null };
    const current = {
      id: "attempt-now",
      issue: "CORE-1",
      task: "join",
      task_key: "join",
      team_run: "team-now",
      team_project: "CORE",
      definition,
      inputs: [],
      launches: [
        {
          number: 1,
          session: standing.session,
          retired: false,
          ...unknownLaunch,
          placement: {
            workspace: "worktree" as const,
            place_key: "current-worktree",
            repository: "acme/widgets",
            revision: HEAD_Y,
          },
        },
      ],
      reports: [standing],
      current: true,
      pass_stands: !delivered,
      delivered,
      independent_for: [],
      findings: [],
    };
    const cancelledSlot = {
      id: "docs",
      key: "docs",
      attempt: "last-docs-attempt",
      team_project: "CORE",
      team_run: "team-before-stop",
      readiness_revision: 5,
      cancelled: true,
      cancel_reason: "Docs moved to the handbook.",
      ready: false,
      launch_ready: false,
      requires_delivery: false,
      produces_work: false,
    };
    const staleReasonSlot = {
      ...cancelledSlot,
      id: "tests",
      key: "tests",
      cancelled: false,
      closed_at: endedAt,
      cancel_reason: "An uncancelled slot must not publish this reason.",
    };
    const legacySlot = { ...cancelledSlot, id: "legacy", key: "legacy", cancel_reason: null };
    const answer = {
      issue: "CORE-1",
      tasks: [],
      task_workflow: {
        issue: "CORE-1",
        project: "CORE",
        revision: 12,
        open: true,
        plan: {
          id: "plan-current",
          issue: "CORE-1",
          generation: 1,
          source: "default",
          artifact_id: null,
          version: null,
          tasks: [{ ...definition, needs: null, attesters: null }],
        },
        tasks: [
          {
            id: "join",
            key: "join",
            attempt: current.id,
            team_run: current.team_run,
            team_project: current.team_project,
            readiness_revision: 4,
            cancelled: false,
            ready: false,
            launch_ready: false,
            requires_delivery: true,
            produces_work: true,
            ...readinessFields,
          },
          cancelledSlot,
          staleReasonSlot,
          legacySlot,
        ],
        attempts: [
          {
            ...current,
            id: "attempt-old",
            team_run: "team-old",
            current: false,
            pass_stands: false,
            delivered: false,
            launches: [
              { number: 1, session: historical.session, retired: true, ...launchFacts },
              {
                number: 2,
                session: "session-retired-without-end",
                retired: true,
                ...unknownLaunch,
              },
              { number: 3, retired: true, ...unknownLaunch },
            ],
            reports: [historical],
          },
          { ...current, previous_attempt: "attempt-old", report: standing, decision: "pass" },
        ],
        grants: [],
        checks: [],
        pull_requests: [],
        failure_rounds: [],
        defects: [],
        ci_failures: [earlierLog, fixLog, unsafeLog, noLog],
      },
    } satisfies IssueSteps;
    const workflow = answer.task_workflow;
    const relatedWorkflow = {
      ...workflow,
      parent: { issue: "CORE-9", task_key: "owner" },
      children: [
        {
          task_key: "docs",
          issue: "CORE-7",
          status: "todo",
          open: true,
          labeled: false,
          workflow: null,
        },
        {
          task_key: "legacy",
          workflow: {
            ...workflow,
            issue: "CORE-8",
            plan: { ...workflow.plan, issue: "CORE-8" },
            tasks: [],
            attempts: [],
            ci_failures: [],
          },
        },
      ],
    };
    const tab = renderTab(async () => ({ ...answer, task_workflow: relatedWorkflow }));
    try {
      const task = await screen.findByRole("region", { name: "Task join" });
      expect(within(task).getByText(/team-now/u)).toBeVisible();
      expect(within(task).queryByText("Work ready") !== null).toBe(readiness !== "older server");
      expect(within(task).queryByText("Awaiting delivery") !== null).toBe(readiness === "standing");
      expect(within(task).getByText("Joined the corrected work")).toBeVisible();
      const prior = within(task).getByRole("article", { name: "Attempt attempt-old" });
      const history = within(prior).getByRole("article", { name: "Report receipt-old" });
      expect(within(history).getByText("Late evidence from the old checkout")).toBeVisible();
      expect(within(history).getByText("Historical")).toBeVisible();
      expect(within(prior).queryByText("Pass stands")).toBeNull();
      expect(within(prior).getByText("Plan model")).toBeVisible();
      expect(within(prior).getByText(planModel)).toBeVisible();
      const originalLaunch = within(prior).getByText("Launch 1 · Retired").closest("li");
      expect(originalLaunch).toBeInTheDocument();
      if (readiness === "older server") {
        expect(originalLaunch).not.toHaveTextContent(/Execution model|Ended/u);
      } else {
        expect(originalLaunch).toHaveTextContent(`Execution model ${executionModel}`);
        expect(originalLaunch).toHaveTextContent("Ended");
        expect(originalLaunch?.querySelector("time")).toHaveAttribute("datetime", endedAt);
      }
      const retiredWithoutEnd = within(prior).getByText("Launch 2 · Retired").closest("li");
      expect(retiredWithoutEnd).toHaveTextContent("End time unavailable");
      expect(retiredWithoutEnd).not.toHaveTextContent(/\bEnded\b/u);
      const retiredWithoutSession = within(prior).getByText("Launch 3 · Retired").closest("li");
      expect(retiredWithoutSession).toHaveTextContent(/^Launch 3 · Retired$/u);
      expect(screen.getByRole("link", { name: "Open CORE-7 Steps" })).toHaveAttribute(
        "href",
        "/issues/CORE-7/steps"
      );
      expect(screen.queryByRole("region", { name: "Workflow CORE-7" })).toBeNull();
      expect(screen.getByRole("link", { name: "Open CORE-8 Steps" })).toHaveAttribute(
        "href",
        "/issues/CORE-8/steps"
      );
      expect(screen.getByRole("region", { name: "Workflow CORE-8" })).toBeVisible();
      expect(screen.getByRole("link", { name: "Open parent CORE-9 Steps" })).toHaveAttribute(
        "href",
        "/issues/CORE-9/steps"
      );
      expect(tab.listSteps.mock.calls).toEqual([["CORE-1"]]);
      const fix = within(within(task).getByRole("article", { name: "Attempt attempt-now" }));
      expect(fix.queryByText(/Execution model|Ended/u)).toBeNull();
      expect(fix.getByText("End time unavailable")).toBeVisible();
      if (readiness !== "older server") {
        expect(originalLaunch).not.toHaveTextContent("End time unavailable");
      }
      const logs = fix.getAllByRole("link", { name: /Log for/u });
      expect(logs).toHaveLength(1);
      expect(logs[0]).toHaveAttribute(
        "href",
        "https://github.com/acme/widgets/actions/runs/20/job/42"
      );
      expect(logs[0]).toHaveAccessibleName("Log for ci / test");
      expect(fix.getByTitle(HEAD_X)).toHaveAttribute(
        "href",
        `https://github.com/acme/widgets/commit/${HEAD_X}`
      );
      expect(fix.getByTitle(HEAD_Y)).toHaveAttribute(
        "href",
        `https://github.com/acme/widgets/commit/${HEAD_Y}`
      );
      expect(within(prior).getByRole("link", { name: "Log for ci / test" })).toHaveAttribute(
        "href",
        "https://github.com/acme/widgets/actions/runs/10/job/21"
      );
      for (const [check, head] of [
        ["ci / lint", unsafeHead],
        ["ci / no log", nullHead],
      ] as const) {
        const failedCheck = fix.getByText(check).closest("li");
        expect(failedCheck).toHaveTextContent("acme/widgets");
        expect(failedCheck?.querySelector(`[title="${head}"]`)).toHaveAttribute(
          "href",
          `https://github.com/acme/widgets/commit/${head}`
        );
        expect(fix.queryByRole("link", { name: `Log for ${check}` })).toBeNull();
        expect(within(prior).queryByText(check)).toBeNull();
      }
      const docs = within(screen.getByRole("region", { name: "Task docs" }));
      expect(within(task).getByText("Team CORE team-now")).toBeVisible();
      expect(docs.getByText("Unheld")).toBeVisible();
      const released = within(screen.getByRole("region", { name: "Task tests" }));
      expect(released.getByText("Unheld")).toBeVisible();
      expect(docs.getByText("Cancelled")).toBeVisible();
      expect(docs.getByText("Docs moved to the handbook.")).toBeVisible();
      expect(screen.queryByText(staleReasonSlot.cancel_reason)).toBeNull();
      const legacy = within(screen.getByRole("region", { name: "Task legacy" }));
      expect(legacy.getByText("Cancelled")).toBeVisible();
      expect(legacy.queryByText(/reason|null/u)).toBeNull();
    } finally {
      tab.restore();
    }
  }
);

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

function planningEvidence(issue: string) {
  const id = `${issue}-planner-attempt`;
  const session = `${issue}-planner-session`;
  return {
    slot: {
      id: "@plan",
      key: "@plan",
      attempt: id,
      readiness_revision: 2,
      cancelled: false,
      ready: false,
      launch_ready: false,
      requires_delivery: false,
      produces_work: false,
    },
    attempts: [
      {
        id,
        issue,
        task: "@plan",
        task_key: "@plan",
        definition: {
          id: "@plan",
          role: "planner",
          guidance: { skills: "", docs: "" },
          role_prompt: null,
        },
        inputs: [],
        launches: [
          {
            number: 1,
            session,
            retired: false,
            placement: {
              workspace: "worktree" as const,
              place_key: "planner-worktree",
              repository: "acme/widgets",
              revision: HEAD_X,
            },
          },
        ],
        reports: [
          {
            id: `${issue}-planner-report`,
            issue,
            run: id,
            launch: 1,
            session,
            summary: `Plan notes for ${issue}`,
            status: "accepted" as const,
            commit: HEAD_Y,
            body: "{}",
          },
        ],
        current: true,
        pass_stands: false,
        delivered: false,
        independent_for: [],
        findings: [],
      },
    ],
  };
}

function expectPlannerAttempt(region: HTMLElement, issue: string) {
  const attempt = within(region).getByRole("article", { name: `Attempt ${issue}-planner-attempt` });
  expect(within(attempt).getByText("planner")).toBeVisible();
  const launch = within(attempt).getByText("Launch 1").closest("li");
  expect(launch?.querySelector("[data-agent-name]")).toHaveAttribute(
    "data-agent-name",
    `${issue}-planner-session`
  );
  expect(launch?.querySelector(`[title="${HEAD_X}"]`)).toHaveAttribute(
    "href",
    `https://github.com/acme/widgets/commit/${HEAD_X}`
  );
  const report = within(attempt).getByRole("article", { name: `Report ${issue}-planner-report` });
  expect(report).toHaveTextContent(`Plan notes for ${issue}`);
  expect(within(report).getByTitle(HEAD_Y)).toBeVisible();
}

test("the Steps tab shows planner attempt evidence without a selected plan", async () => {
  const answer = { issue: "CORE-1", tasks: [], planning: planningEvidence("CORE-1") };
  const tab = renderTab(async () => answer);
  try {
    const planning = await screen.findByRole("region", { name: "Planning custody" });
    expect(within(planning).getByText("Held")).toBeDefined();
    expectPlannerAttempt(planning, "CORE-1");
    expect(screen.queryByRole("region", { name: "Other task runs empty state" })).toBeNull();
  } finally {
    tab.restore();
  }
});

test("the Steps tab shows planner attempt evidence and a link for a bound child without a work plan", async () => {
  const definition = {
    id: "outside",
    role: "implementer",
    guidance: { skills: "", docs: "" },
    role_prompt: null,
    needs: null,
    attesters: null,
    child_issue: "CORE-7",
  };
  const child = {
    issue: "CORE-7",
    status: "in_progress",
    open: true,
    labeled: false,
    task_key: "outside",
    workflow: null,
    planning: planningEvidence("CORE-7"),
  };
  const answer = {
    issue: "CORE-1",
    tasks: [],
    task_workflow: {
      issue: "CORE-1",
      project: "CORE",
      revision: 12,
      open: true,
      plan: {
        id: "owner-plan",
        issue: "CORE-1",
        source: "owner",
        generation: 1,
        artifact_id: "owner-document",
        version: 1,
        tasks: [definition],
      },
      tasks: [
        {
          id: "outside",
          key: "outside",
          readiness_revision: 1,
          cancelled: false,
          ready: false,
          launch_ready: false,
          requires_delivery: false,
          produces_work: true,
        },
      ],
      attempts: [],
      grants: [],
      checks: [],
      pull_requests: [],
      failure_rounds: [],
      defects: [],
      ci_failures: [],
      children: [child],
    },
  } satisfies IssueSteps;
  const tab = renderTab(async () => answer);
  try {
    const host = await screen.findByRole("region", { name: "Task outside" });
    expect(within(host).getByRole("link", { name: "Open CORE-7 Steps" })).toHaveAttribute(
      "href",
      "/issues/CORE-7/steps"
    );
    expectPlannerAttempt(within(host).getByRole("region", { name: "Planning custody" }), "CORE-7");
    expect(screen.queryByRole("region", { name: "Workflow CORE-7" })).toBeNull();
    expect(tab.listSteps.mock.calls).toEqual([["CORE-1"]]);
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

test("Steps shows an authored retro rating on its own report only", async () => {
  const task = "retro";
  const attempt = "retro-attempt";
  const definition = {
    id: task,
    role: "implementer",
    type: "retro",
    guidance: { skills: "", docs: "" },
    role_prompt: null,
  };
  const olderReport = {
    id: "retro-unrated",
    issue: "CORE-1",
    run: attempt,
    launch: 1,
    session: "retro-old-author",
    summary: "An earlier retrospective",
    status: "historical" as const,
    body: "",
  };
  const ratedReport = {
    ...olderReport,
    id: "retro-rated",
    launch: 2,
    session: "retro-author",
    summary: "Retrospective for the completed run",
    status: "accepted" as const,
    rating: 4,
    rating_reason: "The review found the missing rollback.",
  };
  const answer = {
    issue: "CORE-1",
    tasks: [{ task, document: null, needs: null, planned: [], steps: [] }],
    task_workflow: {
      issue: "CORE-1",
      project: "CORE",
      revision: 12,
      open: false,
      plan: {
        id: "retro-plan",
        issue: "CORE-1",
        source: "default",
        generation: 1,
        artifact_id: null,
        version: null,
        tasks: [{ ...definition, needs: null, attesters: null }],
      },
      tasks: [
        {
          id: task,
          key: task,
          attempt,
          readiness_revision: 1,
          cancelled: false,
          ready: false,
          launch_ready: false,
          requires_delivery: false,
          produces_work: false,
        },
      ],
      attempts: [
        {
          id: attempt,
          issue: "CORE-1",
          task,
          task_key: task,
          team_run: "retro-team",
          definition,
          inputs: [],
          launches: [
            { number: 1, session: olderReport.session, retired: true },
            { number: 2, session: ratedReport.session, retired: true },
          ],
          reports: [olderReport, ratedReport],
          current: false,
          pass_stands: false,
          delivered: false,
          independent_for: [],
          findings: [],
        },
      ],
      grants: [],
      checks: [],
      pull_requests: [],
      failure_rounds: [],
      defects: [],
      ci_failures: [],
    },
  } satisfies IssueSteps;
  const tab = renderTab(async () => answer);
  try {
    const unrated = await screen.findByRole("article", { name: "Report retro-unrated" });
    const rated = screen.getByRole("article", { name: "Report retro-rated" });
    expect(unrated).toHaveTextContent("An earlier retrospective");
    expect(unrated).not.toHaveTextContent(/Rating|missing rollback/u);
    expect(rated).toHaveTextContent("Rating 4/5");
    expect(rated).toHaveTextContent("The review found the missing rollback.");
    expect(screen.queryByText("No step of task retro has run yet.")).toBeNull();
  } finally {
    tab.restore();
  }
});
