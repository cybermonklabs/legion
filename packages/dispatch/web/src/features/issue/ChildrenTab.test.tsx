import { beforeAll, expect, spyOn, test } from "bun:test";
import type { IssueTreeRead } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { ApiError, api } from "../../api/client";
import type { IssueChild, IssueDetails } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ChildrenTab } from "./ChildrenTab";

beforeAll(async () => {
  await warmMarkdownRenderer();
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
  referenced_by_count: 0,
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

function childPage(children: IssueChild[], cursor: string | null = null): IssueTreeRead {
  return {
    issue: issue.key,
    comments_before: null,
    converted: false,
    cursor,
    documents: null,
    document_nodes: [],
    nodes: children.map((child) => ({
      attributes: {},
      author: [],
      child,
      child_count: child.subtree_total - 1,
      id: child.key,
      kind: "issue",
      made_at: null,
      parent: { first_line: "", id: issue.key, kind: "issue", supertag: "issue" },
      rank: null,
      role: "tree",
      state: "live",
      supertag: "issue",
      text: child.title,
      visibility: "project",
    })),
    remaining: cursor === null ? null : 1,
    tuples: [],
  };
}

function renderChildren() {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  return render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <ChildrenTab issue={issue} />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

test("ChildrenTab shows each child's subtree progress, activity, and PR link", async () => {
  const getChildren = spyOn(api, "getIssueChildBranch").mockResolvedValue(
    childPage(issue.children ?? [])
  );
  const githubRest = spyOn(api, "githubRest").mockRejectedValue(
    new ApiError(404, { code: "GITHUB_APP_NOT_INSTALLED", error: "no installation" })
  );
  const view = renderChildren();
  try {
    await screen.findByText("1/2 done");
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
    view.unmount();
    githubRest.mockRestore();
    getChildren.mockRestore();
  }
});

test("an issue with no children draws its empty state", async () => {
  const getChildren = spyOn(api, "getIssueChildBranch").mockResolvedValue(childPage([]));
  const view = renderChildren();
  try {
    await screen.findByText("No child issues");
  } finally {
    view.unmount();
    getChildren.mockRestore();
  }
});

test("a failed expansion says so, and Retry draws only that child's children", async () => {
  const grandchild = {
    active_at: "2026-09-16T08:00:00Z",
    blockers: [],
    external_links: [],
    key: "CORE-4",
    status: "todo",
    subtree_done: 0,
    subtree_total: 1,
    title: "A grandchild",
  };
  const getChildren = spyOn(api, "getIssueChildBranch")
    .mockResolvedValueOnce(childPage(issue.children ?? []))
    .mockRejectedValueOnce(new ApiError(503, { code: "UNAVAILABLE", error: "try again" }))
    .mockResolvedValueOnce(childPage([grandchild]));
  const githubRest = spyOn(api, "githubRest").mockRejectedValue(
    new ApiError(404, { code: "GITHUB_APP_NOT_INSTALLED", error: "no installation" })
  );
  const view = renderChildren();
  try {
    const user = userEvent.setup();
    const show = await screen.findByRole("button", { name: "Show the children of CORE-2" });
    expect(getChildren.mock.calls.map(([, branch]) => branch)).toEqual(["CORE-1"]);
    await user.click(show);
    const error = await screen.findByRole("alert");
    expect(error.textContent).toContain("Could not read the children of CORE-2.");
    expect(screen.queryByRole("link", { name: "CORE-4 · A grandchild" })).toBeNull();
    await user.click(within(error).getByRole("button", { name: "Retry" }));
    expect(await screen.findByRole("link", { name: "CORE-4 · A grandchild" })).toBeTruthy();
    expect(getChildren.mock.calls.map(([key, branch]) => [key, branch])).toEqual([
      ["CORE-1", "CORE-1"],
      ["CORE-1", "CORE-2"],
      ["CORE-1", "CORE-2"],
    ]);
  } finally {
    view.unmount();
    getChildren.mockRestore();
    githubRest.mockRestore();
  }
});
