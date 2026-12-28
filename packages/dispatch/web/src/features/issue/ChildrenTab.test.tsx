import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";
import { childBranchPage } from "../../__tests__/child-branch-fixture";
import { answerRequests, requestsThatReachedNetwork } from "../../__tests__/network";
import { TEST_ORIGIN } from "../../__tests__/register-dom";
import { ApiError, api } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { refreshQueries } from "../../api/query-refresh";
import type { DispatchEvent, IssueChild, IssueDetails } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ChildrenTab } from "./ChildrenTab";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const branch: IssueChild = {
  blockers: [],
  key: "CORE-2",
  title: "Branch",
  status: "in_progress",
  subtree_done: 1,
  subtree_total: 2,
  active_at: "2026-09-15T12:00:00Z",
  external_links: [{ url: "https://github.com/owner/repo/pull/12", kind: "github_pr" }],
};
const leaf: IssueChild = {
  blockers: [],
  key: "CORE-3",
  title: "Leaf",
  status: "todo",
  subtree_done: 0,
  subtree_total: 1,
  active_at: "2026-09-14T08:00:00Z",
  external_links: [],
};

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
  children: [branch, leaf],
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

function renderChildren(details = issue) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <ChildrenTab issue={details} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { ...view, queryClient };
}

test("ChildrenTab shows each child's subtree progress, activity, and PR link", async () => {
  const getChildren = spyOn(api, "getIssueChildBranch").mockResolvedValue(
    childBranchPage(issue.key, issue.children ?? [])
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

const childTreePath = "/api/v2/issues/CORE-1/tree";
const childTreeRead = `GET ${childTreePath}`;

function renderChildBranches(pages: Map<string, readonly IssueChild[]>, details = issue) {
  answerRequests(
    http.get("/api/github/rest/repos/owner/repo/pulls/12", () =>
      Response.json({ code: "GITHUB_APP_NOT_INSTALLED", error: "no installation" }, { status: 404 })
    )
  );
  const fetchThroughNetwork = globalThis.fetch;
  const transport = spyOn(globalThis, "fetch").mockImplementation((async (
    input: RequestInfo | URL,
    init?: RequestInit
  ) => {
    const response = await fetchThroughNetwork(input, init);
    if (response.status !== 500) return response;
    const request = new Request(input, init);
    const url = new URL(request.url);
    const branchKey = url.searchParams.get("branch");
    if (
      request.method !== "GET" ||
      url.pathname !== childTreePath ||
      url.searchParams.size !== 2 ||
      url.searchParams.get("kind") !== "issue" ||
      branchKey === null
    ) {
      return response;
    }
    const page = pages.get(branchKey);
    if (page === undefined) return response;
    const refusal = (await response.clone().json()) as { message?: string };
    if (
      refusal.message !==
      `a unit test's request reached the network, answered by nothing: ${childTreeRead}`
    ) {
      return response;
    }
    return Response.json(childBranchPage(issue.key, page));
  }) as typeof globalThis.fetch);
  const view = renderChildren(details);
  return {
    ...view,
    close() {
      view.unmount();
      view.queryClient.clear();
      transport.mockRestore();
    },
  };
}

function expectNoMapOrProjectReads(requests: string[]): void {
  expect(
    requests.filter((request) => /^GET \/api\/v[12]\/issues\/[^/]+\/map$/.test(request))
  ).toEqual([]);
  expect(
    requests.filter((request) => /^GET \/api\/v[12]\/(?:projects\/[^/]+\/)?issues$/.test(request))
  ).toEqual([]);
}

function expectChildBranchReads(expected: number): void {
  const requests = requestsThatReachedNetwork();
  expectNoMapOrProjectReads(requests);
  expect(requests).toEqual(Array.from({ length: expected }, () => childTreeRead));
}

function childLinks(): string[] {
  return screen
    .getAllByRole("link", { name: /^CORE-\d+ · / })
    .map((link) => link.getAttribute("href") ?? "");
}

function refreshAfterChildEvent(
  queryClient: QueryClient,
  type: "issue.created" | "issue.updated",
  key: string,
  ancestors: string[]
): void {
  const event = {
    actor: { id: "alice", kind: "user" },
    created_at: issue.updated_at,
    id: 1,
    issue_key: key,
    notify: true,
    payload: { key, ancestors },
    project: issue.project,
    seq: 1,
    type,
  } as DispatchEvent;
  act(() => refreshQueries(queryClient, eventRefreshTargets(event, "alice")));
}

test("an unanswered map or project read fails the Children traffic assertion", async () => {
  for (const path of [
    "/api/v2/issues/CORE-1/map",
    "/api/v1/projects/CORE/issues",
    "/api/v2/projects/CORE/issues",
    "/api/v1/issues?project=CORE",
  ]) {
    const url = new URL(path, TEST_ORIGIN);
    expect((await fetch(url)).status).toBe(500);
    const requests = requestsThatReachedNetwork();
    expect(requests).toEqual([`GET ${url.pathname}`]);
    expect(() => expectNoMapOrProjectReads(requests)).toThrow();
  }
});

test("children are listed in order and only a branch can be expanded", async () => {
  const grandchild = { ...leaf, key: "CORE-4", title: "A grandchild" };
  const view = renderChildBranches(
    new Map([
      [issue.key, [branch, leaf]],
      [branch.key, [grandchild]],
    ])
  );
  try {
    const show = await screen.findByRole("button", { name: "Show the children of CORE-2" });
    expect(childLinks()).toEqual(["/issues/CORE-2", "/issues/CORE-3"]);
    expect(screen.queryByRole("button", { name: "Show the children of CORE-3" })).toBeNull();
    expectChildBranchReads(1);

    await userEvent.setup().click(show);
    await screen.findByRole("link", { name: "CORE-4 · A grandchild" });
    expect(childLinks()).toEqual(["/issues/CORE-2", "/issues/CORE-4", "/issues/CORE-3"]);
    expect(screen.queryByTestId("issue-map")).toBeNull();
    expectChildBranchReads(1);
  } finally {
    view.close();
  }
});

test("an issue with no children draws its empty state", async () => {
  const view = renderChildBranches(new Map([[issue.key, []]]), { ...issue, children: [] });
  try {
    await screen.findByText("No child issues");
    expect(screen.queryByRole("list", { name: "Child issues" })).toBeNull();
    expect(screen.queryByTestId("issue-map")).toBeNull();
    expectChildBranchReads(1);
  } finally {
    view.close();
  }
});

test("the first child to arrive while Children is hidden appears when it is shown", async () => {
  const pages = new Map<string, readonly IssueChild[]>([[issue.key, []]]);
  const view = renderChildBranches(pages, { ...issue, children: [] });
  try {
    await screen.findByText("No child issues");
    expectChildBranchReads(1);
    view.container.hidden = true;

    pages.set(issue.key, [leaf]);
    refreshAfterChildEvent(view.queryClient, "issue.created", leaf.key, [issue.key]);
    await screen.findByText("CORE-3 · Leaf");
    view.container.hidden = false;

    expect(childLinks()).toEqual(["/issues/CORE-3"]);
    expect(screen.queryByText("No child issues")).toBeNull();
    expect(screen.queryByTestId("issue-map")).toBeNull();
    expectChildBranchReads(1);
  } finally {
    view.close();
  }
});

test("a live move draws the branch beneath its new parent", async () => {
  const pages = new Map<string, readonly IssueChild[]>([[issue.key, [branch, leaf]]]);
  const view = renderChildBranches(pages);
  try {
    await screen.findByRole("link", { name: "CORE-2 · Branch" });
    expect(childLinks()).toEqual(["/issues/CORE-2", "/issues/CORE-3"]);
    expectChildBranchReads(1);

    pages.set(issue.key, [{ ...leaf, subtree_done: 1, subtree_total: 3 }]);
    pages.set(leaf.key, [branch]);
    refreshAfterChildEvent(view.queryClient, "issue.updated", branch.key, [leaf.key, issue.key]);

    const show = await screen.findByRole("button", { name: "Show the children of CORE-3" });
    expect(childLinks()).toEqual(["/issues/CORE-3"]);
    expect(screen.getByText("1/3 done")).toBeTruthy();
    await userEvent.setup().click(show);
    await screen.findByRole("link", { name: "CORE-2 · Branch" });
    expect(childLinks()).toEqual(["/issues/CORE-3", "/issues/CORE-2"]);
    expect(screen.queryByTestId("issue-map")).toBeNull();
    expectChildBranchReads(2);
  } finally {
    view.close();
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
    .mockResolvedValueOnce(childBranchPage(issue.key, issue.children ?? []))
    .mockRejectedValueOnce(new ApiError(503, { code: "UNAVAILABLE", error: "try again" }))
    .mockResolvedValueOnce(childBranchPage(issue.key, [grandchild]));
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
