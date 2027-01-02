import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, useLocation, useNavigate } from "react-router-dom";

import { issue } from "../margin/margin-fixture";
import { buildIssuePath, type IssueTab } from "../refs/page-routes";
import { IssueTabs } from "./IssueTabs";
import { issueTabs } from "./issue-tab-list";

const PAGE = {
  asked: undefined,
  threads: false,
  tree: false,
  views: "today",
  works: false,
  written: true,
} as const;

function TabsHarness() {
  const location = useLocation();
  const navigate = useNavigate();
  return (
    <>
      <IssueTabs
        activeTab={location.pathname.split("/").at(-1) as IssueTab}
        issue={{ ...issue, artifact_count: 2 }}
        onBeforeTabChange={() => {}}
        onSelect={(kind) => navigate(buildIssuePath({ key: "CORE-1", kind }))}
        page={PAGE}
      />
      <output data-testid="location">{location.pathname}</output>
    </>
  );
}

test("the one row holds the conversation and its four documents after Dashboard, then Threads where the issue has them, then the rest", () => {
  const labels = (threads: boolean, waiting = 0) =>
    issueTabs(threads, { threads: waiting }).map((tab) =>
      tab.count === undefined ? tab.label : `${tab.label} ${tab.count}`
    );
  const before = ["Dashboard", "Conversation", "Spec", "Verification", "Decisions", "Plan"];
  const after = ["Artifacts", "Children", "Activity", "Collaborators"];
  expect(labels(false)).toEqual([...before, ...after]);
  expect(labels(true)).toEqual([...before, "Threads", ...after]);
  expect(labels(true, 3)).toEqual([...before, "Threads 3", ...after]);
});

test("each tab of the row opens its own address and is then the one selected tab", async () => {
  const user = userEvent.setup();
  const view = render(
    <MemoryRouter initialEntries={["/issues/CORE-1/conversation"]}>
      <QueryClientProvider client={new QueryClient()}>
        <TabsHarness />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const row = screen.getByRole("tablist", { name: "Issue detail" });
    expect(screen.getAllByRole("tab").map((tab) => tab.textContent?.trim())).toEqual([
      "Dashboard",
      "Conversation",
      "Spec",
      "Verification",
      "Decisions",
      "Plan",
      "Artifacts 2",
      "Children",
      "Activity",
      "Collaborators",
    ]);
    for (const tab of screen.getAllByRole("tab")) {
      const place = tab.id.replace(/^issue-(.+)-tab$/u, "$1");
      expect(tab.parentElement).toBe(row);
      await user.click(tab);
      expect(screen.getByTestId("location").textContent).toBe(`/issues/CORE-1/${place}`);
      expect(screen.getAllByRole("tab", { selected: true })).toEqual([tab]);
      expect(tab.getAttribute("aria-controls")).toBe(`issue-${place}-panel`);
    }
  } finally {
    view.unmount();
  }
});

test("a count that goes leaves its place held and empty, on the issue it was shown for and on another", () => {
  const row = (issueKey: string, artifactCount: number) => (
    <QueryClientProvider client={new QueryClient()}>
      <IssueTabs
        activeTab="conversation"
        issue={{ ...issue, artifact_count: artifactCount, key: issueKey }}
        onBeforeTabChange={() => {}}
        onSelect={() => {}}
        page={PAGE}
      />
    </QueryClientProvider>
  );
  const view = render(row("CORE-1", 2));

  try {
    const room = (name = "Artifacts") =>
      screen.getByRole("tab", { name }).querySelector("[data-count-room]");
    expect(room("Artifacts 2")).toBeNull();
    view.rerender(row("CORE-1", 0));
    expect(room()).toHaveAttribute("aria-hidden", "true");
    expect(room()).toHaveAttribute("data-kept", "2");
    view.rerender(row("CORE-2", 0));
    expect(room()).toHaveAttribute("aria-hidden", "true");
    expect(room()).toHaveAttribute("data-kept", "");
  } finally {
    view.unmount();
  }
});
