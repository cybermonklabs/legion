import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { screen, waitFor, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { renderWithQueries } from "../../__tests__/query-provider";
import { api } from "../../api/client";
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
        block_id: "deployed-default-branch",
        text: "Check the default branch deployment",
        when: "default_branch",
        subject: "production",
        pass_stands: { answer: "unknown", reason: "no_result_from_deploy" },
        results: [],
      },
      {
        block_id: "unread-results",
        text: "Read the deployment results",
        when: "after_merge",
        subject: "production",
        pass_stands: { answer: "unknown", reason: "read_failed" },
        results: [],
      },
      {
        block_id: "missing-program",
        text: "Check the unnamed program",
        when: "after_merge",
        subject: "production",
        pass_stands: { answer: "unknown", reason: "program_not_named" },
        results: [],
      },
      {
        block_id: "unplaced-deployment",
        text: "Check the deployment commit",
        when: "after_merge",
        subject: "production",
        pass_stands: { answer: "unknown", reason: "not_placed" },
        results: [],
      },
      {
        block_id: "failed-deployment-check",
        text: "Check the response from production",
        when: "after_merge",
        subject: "production",
        pass_stands: { answer: "no", reason: "fail" },
        results: [],
      },
      {
        block_id: "older-response",
        text: "Check from a server without standing",
        when: "after_merge",
        subject: "production",
        results: [],
      },
      {
        block_id: "verified",
        text: "A verification that passed",
        when: "after_merge",
        subject: "production",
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
      "Smoke test the production deployment: Cannot tell",
      "Verify the upgrade after merge: No result",
      "Check the default branch deployment: Cannot tell",
      "Read the deployment results: Cannot tell",
      "Check the unnamed program: Cannot tell",
      "Check the deployment commit: Cannot tell",
      "Check the response from production: Failed",
      "Check from a server without standing: Could not read",
    ]);
  }
});

test.each(["loading", "failed"] as const)(
  "child steps keep work visible while the verification read is %s",
  async (state) => {
    const client = new QueryClient({
      defaultOptions: { queries: { staleTime: Infinity, retry: false } },
    });
    client.setQueryData(["issue", child, "work-record"], {
      issue_key: child,
      tasks: [{ ...emptyTask, task_id: "original-build", state: "done" }],
    });
    const read = Promise.withResolvers<never>();
    const getResults = spyOn(api, "getIssueResults").mockReturnValue(read.promise);
    const view = renderWithQueries(<StepsTab issueKey={child} active engine />, {
      wrapper: ({ children }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    });
    try {
      if (state === "loading") {
        expect(screen.getByRole("status")).toHaveTextContent("Loading verification checks");
      } else {
        read.reject(new Error("results unavailable"));
        await waitFor(() => {
          expect(client.getQueryState(["issue", child, "results"])?.status).toBe("error");
        });
        expect(screen.getByRole("alert")).toHaveTextContent("Could not load verification checks.");
        expect(screen.getByRole("button", { name: "Retry" })).toBeInTheDocument();
      }
      expect(screen.getByText("original-build")).toBeInTheDocument();
      expect(screen.getByText("done")).toBeInTheDocument();
    } finally {
      view.unmount();
      getResults.mockRestore();
    }
  }
);
