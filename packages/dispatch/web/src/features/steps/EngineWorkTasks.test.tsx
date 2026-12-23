import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { screen, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { renderWithQueries } from "../../__tests__/query-provider";
import { PlanTab } from "../plan/PlanTab";
import { StepsTab } from "./StepsTab";

const parent = "CORE-1";
const child = "CORE-2";
const emptyTask = { steps: [], needs: [], open_requests: [], pull_requests: [] };

test("the parent plan and child steps show the same original attempts without granting verification", async () => {
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity, retry: false } },
  });
  const request = "5baa472e-a407-4af7-b7b9-b9f047674e00";
  const failed = "31fda1f5-bd3c-4359-b655-eb5abb047f09";
  const replacement = "7df964c9-07e1-44de-aace-d4dbecd233d9";
  const sharedRequests = [{ request_id: request, task_id: "subsystem", task_issue_key: child }];
  const sharedFacts = [
    { request_id: request, session_attempt: failed, role: "implementer", state: "failed" },
    { request_id: request, session_attempt: replacement, role: "implementer", state: "running" },
  ];
  client.setQueryData(["issue", parent, "work-record"], {
    tasks: [
      {
        ...emptyTask,
        task_id: "subsystem",
        state: "open",
        sub_owner: { child_issue: child, request_id: request },
      },
    ],
    issue_key: parent,
    session_requests: sharedRequests,
    session_facts: sharedFacts,
    reports: [],
    checks: [],
  });
  client.setQueryData(["issue", child, "work-record"], {
    tasks: [{ ...emptyTask, task_id: "original-build", state: "done" }],
    issue_key: child,
    session_requests: [{ request_id: request, task_id: "original-build", task_issue_key: child }],
    session_facts: sharedFacts,
    reports: [{ request_id: request, session_attempt: replacement, outcome: "pass", late: false }],
    checks: [{ evidence_id: "original-check", check_id: "integration", standing: "stale" }],
  });
  client.setQueryData(["issue", parent, "results"], { checks: [] });
  client.setQueryData(["issue", child, "results"], {
    checks: [
      {
        block_id: "production-smoke",
        text: "Smoke test the production deployment",
        when: "after_merge",
        subject: "production",
        pass_stands: { answer: "unknown", reason: "no_deploy" },
        results: [],
      },
      {
        block_id: "verify-upgrade",
        text: "Verify the upgrade after merge",
        when: "after_merge",
        pass_stands: { answer: "no", reason: "no_result" },
        results: [],
      },
      {
        block_id: "verified",
        text: "A verification that passed",
        when: "after_merge",
        pass_stands: { answer: "yes" },
      },
      {
        block_id: "unit-tests",
        text: "A check before merge",
        when: "before_merge",
        pass_stands: { answer: "no", reason: "no_result" },
        results: [],
      },
    ],
  });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    </MemoryRouter>
  );
  renderWithQueries(
    <>
      <section aria-label="Parent view">
        <PlanTab artifact={undefined} issueKey={parent} engine />
      </section>
      <section aria-label="Child view">
        <StepsTab issueKey={child} active engine />
      </section>
    </>,
    { wrapper }
  );
  const plan = within(screen.getByRole("region", { name: "Parent view" }));
  expect(await plan.findByRole("link", { name: child })).toHaveAttribute(
    "href",
    `/issues/${child}/steps`
  );
  expect(plan.getAllByText(failed)).toHaveLength(1);
  expect(plan.getAllByText(replacement)).toHaveLength(1);
  const steps = within(screen.getByRole("region", { name: "Child view" }));
  for (const view of [plan, steps].map((side) =>
    within(side.getByRole("region", { name: `${child} work record` }))
  )) {
    expect(await view.findByText("original-build")).toBeInTheDocument();
    expect(view.getByText(failed)).toBeInTheDocument();
    expect(view.getByText(replacement)).toBeInTheDocument();
    expect(view.getByText("failed")).toBeInTheDocument();
    expect(view.getByText("done")).toBeInTheDocument();
    expect(view.getByText("pass")).toBeInTheDocument();
    const checks = within(view.getByRole("list", { name: "Recorded checks" }));
    expect(checks.getAllByRole("listitem").map((item) => item.textContent)).toEqual([
      "integration: stale",
    ]);
    const pending = within(view.getByRole("list", { name: "Pending production verification" }));
    expect(pending.getAllByRole("listitem").map((item) => item.textContent)).toEqual([
      "Smoke test the production deployment: pending",
      "Verify the upgrade after merge: pending",
    ]);
  }
});
