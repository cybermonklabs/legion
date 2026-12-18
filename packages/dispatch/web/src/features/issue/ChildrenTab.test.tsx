import { afterEach, beforeAll, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { settle } from "../../__tests__/fake-clock";
import { api } from "../../__tests__/shared-api";
import { ApiError } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import type { IssueDetails } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ChildrenTab } from "./ChildrenTab";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

// An issue with children draws the map of its tree above the list, which reads the map
// route: every row answers that read, since a request nothing answers fails its row. The answer
// is empty unless the row gives its own, so no row but the map's own reads a card.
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
      key: "CORE-2",
      title: "Branch",
      status: "in_progress",
      subtree_done: 1,
      subtree_total: 2,
      active_at: "2026-09-15T12:00:00Z",
      external_links: [{ url: "https://github.com/owner/repo/pull/12", kind: "github_pr" }],
    },
    {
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

function renderChildren() {
  const queryClient = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  return render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <ChildrenTab issue={issue} visible />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

/** Lets the map's chunk finish loading inside act. The tab draws the map above the list through a
 *  lazy boundary (`ChildrenTab`'s `IssueMap`), so the first row in the file to draw it starts
 *  loading the chunk, and a row that reads only the list can end before the chunk has loaded.
 *  React reports a suspended chunk that finishes loading outside act (`pingSuspendedRoot`),
 *  whether or not the tab is still mounted: an "update outside act" with no component, after the
 *  row's body. */
async function loadMapChunk(): Promise<void> {
  await act(async () => {
    // The chunk the lazy boundary loads. A static import would load it before the rows begin,
    // where the web-cold lane (`hold-lazy-loads.ts`) cannot hold it back.
    await import("../issue-map/IssueMap");
  });
}

test("ChildrenTab shows each child's subtree progress, activity, and PR link", async () => {
  // The GitHub App cannot read the repository: GitHubLink must still render the link itself.
  const githubRest = spyOn(api, "githubRest").mockRejectedValue(
    new ApiError(404, { code: "GITHUB_APP_NOT_INSTALLED", error: "no installation" })
  );
  const view = renderChildren();
  try {
    // Read as the tab first draws: when this row is the first in the file to draw it, the map's
    // chunk is still loading, and the list must not wait for it.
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

test("the map of the tree stands above the list of children, and is read for the issue", async () => {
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
    await screen.findByTestId("issue-map");
    expect(
      [...view.container.querySelectorAll('[data-testid="issue-map"], ul')].map(
        (drawn) => drawn.tagName
      )
    ).toEqual(["SECTION", "UL"]);
    expect(getIssueMap.mock.calls).toEqual([["CORE-1"]]);
  } finally {
    view.unmount();
    githubRest.mockRestore();
  }
});

test("an issue with no children draws no map, and reads none", async () => {
  const view = render(
    <MemoryRouter>
      <QueryClientProvider
        client={new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <ChildrenTab issue={{ ...issue, children: [] }} visible />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    screen.getByText("No child issues");
    // Long enough for the map's chunk to have loaded and read, had the tab drawn it.
    await settle();
    expect(screen.queryByTestId("issue-map")).toBeNull();
    expect(getIssueMap).not.toHaveBeenCalled();
  } finally {
    view.unmount();
  }
});

test("a hidden Children tab does not read its first child's map until it becomes visible", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const firstChild = issue.children?.[0];
  if (firstChild === undefined) throw new Error("the fixture has no child");
  const child = { ...firstChild, external_links: [] };
  const draw = (visible: boolean, children: IssueDetails["children"]) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <ChildrenTab issue={{ ...issue, children }} visible={visible} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(draw(true, []));
  try {
    screen.getByText("No child issues");
    view.rerender(draw(false, []));
    await act(async () => {
      view.rerender(draw(false, [child]));
      // Wait for the lazy boundary, so an unfinished import cannot hide an unwanted read.
      await import("../issue-map/IssueMap");
    });
    expect(getIssueMap).not.toHaveBeenCalled();

    view.rerender(draw(true, [child]));
    await screen.findByRole("link", { name: "CORE-2 · Branch" });
    await waitFor(() => expect(getIssueMap).toHaveBeenCalledTimes(1));
    expect(getIssueMap.mock.calls).toEqual([["CORE-1"]]);

    view.rerender(draw(false, [child]));
    await client.invalidateQueries({ queryKey: ["issue-map", issue.key] });
    await settle();
    expect(getIssueMap.mock.calls).toEqual([["CORE-1"]]);
  } finally {
    view.unmount();
    client.clear();
  }
});
