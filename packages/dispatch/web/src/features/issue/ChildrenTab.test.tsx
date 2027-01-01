import { afterEach, beforeAll, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { settle } from "../../__tests__/fake-clock";
import { ApiError, api } from "../../api/client";
import type { IssueDetails } from "../../api/types";
import { PlanDrawingPage } from "../going/page/Planned";
import { resetPagePlan, setPagePlan } from "../going/page/page-plan";
import { changePlan, planRow } from "../going/plan-card/plan-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ChildrenTab } from "./ChildrenTab";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

let getIssueMap: Mock<typeof api.getIssueMap>;

beforeEach(() => {
  getIssueMap = spyOn(api, "getIssueMap").mockResolvedValue({
    arrows: [],
    lanes: [],
    outside: [],
  });
});

afterEach(() => {
  getIssueMap.mockRestore();
});

const issue: IssueDetails = {
  route_status: null,
  route_holder: null,
  route_status_reason: null,
  holder_state: null,
  last_seen: null,
  takeable_at: null,
  advances: [],
  advances_revision: 0,
  artifacts: [],
  children: [
    {
      blockers: [],
      key: "CORE-2",
      title: "Branch",
      status: "in_progress",
      subtree_done: 1,
      subtree_total: 2,
      active_at: "2026-09-15T12:00:00Z",
      external_links: [{ url: "https://github.com/owner/repo/pull/12", kind: "github_pr" }],
    },
    {
      blockers: [],
      key: "CORE-3",
      title: "Leaf",
      status: "todo",
      subtree_done: 0,
      subtree_total: 1,
      active_at: "2026-09-14T08:00:00Z",
      external_links: [],
    },
  ],
  closed_at: null,
  created_at: "2026-09-09T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  design_gates: [],
  due_date: null,
  external_links: [],
  key: "CORE-1",
  labels: [],
  last_seq: 4,
  number: 1,
  open_asks: [],
  progress: { tasks: null, children: null },
  parent: null,
  blocked_by: [],
  needs: [],
  assignee: null,
  claim: null,
  components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
  plan_artifact_id: "",
  decisions_artifact_id: "",
  primary_artifact_id: "artifact-1",
  verification_artifact_id: "",
  project: "CORE",
  referenced_by_count: null,
  route: null,
  repo: null,
  resolved_repo: null,
  status: "todo",
  priority: null,
  priority_from: null,
  resolved_priority: null,
  rank: "U",
  title: "Root",
  updated_at: "2026-09-09T00:00:00Z",
};

function renderChildren() {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  return render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <PlanDrawingPage>
          <ChildrenTab issue={issue} />
        </PlanDrawingPage>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

async function loadMapChunk(): Promise<void> {
  await act(async () => {
    await import("../issue-map/IssueMap");
  });
}

test("ChildrenTab shows each child's subtree progress, activity, and PR link", async () => {
  const githubRest = spyOn(api, "githubRest").mockRejectedValue(
    new ApiError(404, { code: "GITHUB_APP_NOT_INSTALLED", error: "no installation" })
  );
  const view = renderChildren();
  try {
    screen.getByText("1/2 done");
    screen.getByText("0/1 done");

    const times = view.container.querySelectorAll("time");
    expect([...times].map((time) => time.getAttribute("datetime"))).toEqual([
      "2026-09-15T12:00:00Z",
      "2026-09-14T08:00:00Z",
    ]);

    const pullRequest = (await screen.findByRole("link", { name: /#12/ })) as HTMLAnchorElement;
    expect(pullRequest.getAttribute("href")).toBe("https://github.com/owner/repo/pull/12");

    const branch = screen.getByRole("link", { name: "CORE-2 · Branch" }) as HTMLAnchorElement;
    expect(branch.getAttribute("href")).toBe("/issues/CORE-2");
  } finally {
    await loadMapChunk();
    view.unmount();
    githubRest.mockRestore();
  }
});

test("an issue with children shows the list without reading or drawing its map", async () => {
  getIssueMap.mockResolvedValue({
    arrows: [],
    lanes: [
      {
        cards: [
          {
            active_at: "2026-09-15T12:00:00Z",
            column: 0,
            key: "CORE-2",
            priority: null,
            priority_from: null,
            resolved_priority: null,
            status: "in_progress",
            subtree_done: 1,
            subtree_total: 2,
            title: "Branch",
          },
        ],
        head: null,
      },
    ],
    outside: [],
  });
  const githubRest = spyOn(api, "githubRest").mockRejectedValue(
    new ApiError(404, { code: "GITHUB_APP_NOT_INSTALLED", error: "no installation" })
  );
  const view = renderChildren();
  try {
    await loadMapChunk();
    await settle();
    expect(getIssueMap).not.toHaveBeenCalled();
    expect(screen.queryByTestId("issue-map")).toBeNull();
    expect(screen.getByRole("list").children).toHaveLength(2);
  } finally {
    view.unmount();
    githubRest.mockRestore();
  }
});

test("an issue with no children draws no map, and reads none", async () => {
  const view = render(
    <MemoryRouter>
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <ChildrenTab issue={{ ...issue, children: [] }} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    screen.getByText("No child issues");
    await settle();
    expect(screen.queryByTestId("issue-map")).toBeNull();
    expect(getIssueMap).not.toHaveBeenCalled();
  } finally {
    view.unmount();
  }
});

test("the Children tab draws a child's planned change at that child, and the plan's new children after the list", async () => {
  const githubRest = spyOn(api, "githubRest").mockRejectedValue(
    new ApiError(404, { code: "GITHUB_APP_NOT_INSTALLED", error: "no installation" })
  );
  const view = renderChildren();
  try {
    act(() => {
      setPagePlan({
        edits: {},
        plan: changePlan([
          planRow(0, { issue: "CORE-3", item: "CORE-3" }),
          planRow(1, {
            after: { parent: "CORE-1", title: "Parse footnotes" },
            class: "create_plain",
            issue: undefined,
            item: "CORE",
          }),
        ]),
        runId: "run-1",
        ticks: {},
        values: {},
      });
    });
    const items = screen.getByRole("list").children;
    expect(items).toHaveLength(2);
    expect(items[0]).not.toHaveTextContent("P1");
    expect(items[1]).toHaveTextContent("P1");
    expect(screen.getByTestId("going-planned-new")).toHaveTextContent("Parse footnotes");
    expect(screen.getByTestId("going-planned-new").closest("ul")).toBeNull();
  } finally {
    act(() => {
      resetPagePlan();
    });
    view.unmount();
    githubRest.mockRestore();
  }
});
