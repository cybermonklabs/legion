import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, type NavigateFunction, useNavigate } from "react-router-dom";

import { ApiError, api } from "../api/client";
import { issueQuery } from "../api/queries";
import type { Comment, IssueDetails } from "../api/types";
import { AuthGate, DASHBOARD_ROUTES } from "../app";
import { readComment } from "../features/issue-page/outline-fixtures";
import { stubReads } from "../features/issue-page/slots/stage-fixtures";
import { ROUTES } from "../route-data";
import { preloadableLazy, ROUTE_LOADERS } from "../route-loaders";
import { nextFrame } from "./frames";
import "../features/issue-page/IssuePage";
import "../features/issue-page/IssueOutlinePage";
import "../features/margin/Margin";

const issue: IssueDetails = {
  advances: [],
  advances_revision: 0,
  artifacts: [],
  assignee: null,
  blocked_by: [],
  children: [],
  claim: null,
  closed_at: null,
  components: { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
  created_at: "2026-09-10T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  decisions_artifact_id: "",
  design_gates: [],
  due_date: null,
  external_links: [],
  holder_state: null,
  key: "CORE-1",
  labels: [],
  last_seen: null,
  last_seq: 0,
  needs: [],
  number: 1,
  open_asks: [],
  parent: null,
  plan_artifact_id: "",
  primary_artifact_id: "",
  priority: null,
  priority_from: null,
  progress: { children: null, tasks: null },
  project: "CORE",
  rank: "U",
  referenced_by_count: 0,
  repo: null,
  resolved_priority: null,
  resolved_repo: null,
  route: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
  status: "todo",
  takeable_at: null,
  title: "The page drawn again",
  updated_at: "2026-09-10T00:00:00Z",
  verification_artifact_id: "",
};

const comment = {
  author: { id: "alice", kind: "user" },
  body: "The first words.",
  created_at: "2026-09-10T00:00:01Z",
  id: "comment-1",
  issue_key: issue.key,
  replies: [],
  updated_at: "2026-09-10T00:00:01Z",
} as unknown as Comment;

const second = {
  author: { id: "alice", kind: "user" },
  body: "The words after them.",
  created_at: "2026-09-10T00:00:02Z",
  id: "comment-2",
  issue_key: issue.key,
  replies: [],
  updated_at: "2026-09-10T00:00:02Z",
} as unknown as Comment;

const steer: { navigate?: NavigateFunction } = {};
function Steer(): null {
  steer.navigate = useNavigate();
  return null;
}

let stubs: { mockRestore(): void }[] = [];
const originalMatchMedia = window.matchMedia;

afterEach(() => {
  try {
    cleanup();
  } finally {
    window.matchMedia = originalMatchMedia;
    for (const stub of stubs) stub.mockRestore();
    stubs = [];
  }
});

function focusedRow(): string | null {
  return document.activeElement?.closest("[data-node-row]")?.getAttribute("data-node-id") ?? null;
}

function drawnAgainStubs(
  holds: "agents" | "inbox",
  comments: Comment[] = [comment, second]
): () => Promise<void> {
  const entry = ROUTES.find(({ id }) => id === holds);
  const destination = DASHBOARD_ROUTES.find(({ path }) => path === entry?.paths[0]);
  if (entry === undefined || destination === undefined) {
    throw new Error(`The shell has no route to hold for ${holds}`);
  }
  window.matchMedia = ((query: string) =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: false,
      media: query,
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
  const code = Promise.withResolvers<void>();
  const route = code.promise.then(ROUTE_LOADERS[holds]);
  const originalElement = destination.element;
  const { component: HeldPage } = preloadableLazy(() => route);
  stubs = [
    ...stubReads(),
    spyOn(api, "listMyReplies").mockResolvedValue({
      as_of: "",
      limit: 0,
      offset: 0,
      rows: [],
      total: 0,
    }),
    spyOn(api, "getCredentialPending").mockResolvedValue(null),
    spyOn(api, "getAsksWaitingCount").mockResolvedValue({ count: 0 }),
    spyOn(api, "getMyState").mockResolvedValue({}),
    spyOn(api, "getMyAgentState").mockResolvedValue({}),
    spyOn(api, "listAgents").mockResolvedValue([]),
    spyOn(api, "listProjects").mockResolvedValue([]),
    spyOn(api, "listIssues").mockResolvedValue([]),
    {
      mockRestore: () => {
        destination.element = originalElement;
      },
    },
    spyOn(api, "getIssue").mockResolvedValue(issue),
    spyOn(api, "listComments").mockResolvedValue(comments),
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "listSteps").mockResolvedValue({ issue: issue.key, tasks: [] }),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
    spyOn(api, "getIssueSubscribers").mockResolvedValue([]),
    spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]),
    spyOn(api, "getIssueCollaborators").mockResolvedValue({
      agents: [],
      issue_key: issue.key,
      legion_registry: "ok",
      people: [],
    }),
  ];
  destination.element = <HeldPage route={entry} />;
  return async () => {
    code.resolve();
    await route;
  };
}

test("the issue page drawn again after the shell's fallback opens on a row again", async () => {
  const releaseInbox = drawnAgainStubs("inbox");
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  try {
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={[`/issues/${issue.key}/conversation?issue_page=new`]}>
          <AuthGate />
          <Steer />
        </MemoryRouter>
      </QueryClientProvider>
    );

    const column = await screen.findByTestId("issue-column");
    const tree = column.querySelector('[role="tree"]');
    expect(tree, "the page drew no outline").not.toBeNull();
    await act(nextFrame);
    await waitFor(() => expect(focusedRow(), "the page opened on no row").toBe(comment.id));

    await userEvent.setup({ document }).keyboard("{Shift>}S{/Shift}");

    await act(async () => steer.navigate?.("/"));
    expect(
      document.querySelector("[data-issue-page]"),
      "the shell took the page away instead of hiding it under its fallback"
    ).not.toBeNull();
    expect(
      document.querySelector('main [aria-busy="true"]'),
      "the shell drew no fallback for the route whose code is held"
    ).not.toBeNull();
    expect(focusedRow(), "the hidden page kept the focus of its row").toBeNull();

    await act(async () => steer.navigate?.(-1));
    expect(
      await screen.findByTestId("issue-column"),
      "the shell drew another column rather than the one it had kept"
    ).toBe(column);
    expect(
      document.querySelector('[data-testid="issue-column"] [role="tree"]'),
      "the outline was drawn again rather than kept through the fallback"
    ).toBe(tree);
    await act(nextFrame);
    await act(nextFrame);
    await waitFor(() =>
      expect(focusedRow(), "the page drawn again opened on no row").toBe(comment.id)
    );
  } finally {
    await act(releaseInbox);
  }
});

test("the page drawn again at an address lands that row again, not the first", async () => {
  const releaseAgents = drawnAgainStubs("agents");
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  try {
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter
          initialEntries={[`/issues/${issue.key}/conversation?issue_page=new&comment=${second.id}`]}
        >
          <AuthGate />
          <Steer />
        </MemoryRouter>
      </QueryClientProvider>
    );

    const column = await screen.findByTestId("issue-column");
    const tree = column.querySelector('[role="tree"]');
    expect(tree, "the page drew no outline").not.toBeNull();
    await act(nextFrame);
    await waitFor(() => expect(focusedRow(), "the address took no row").toBe(second.id));

    await userEvent.setup({ document }).keyboard("{Shift>}S{/Shift}");
    await act(async () => steer.navigate?.("/agents"));
    expect(
      document.querySelector('main [aria-busy="true"]'),
      "the shell drew no fallback for the route whose code is held"
    ).not.toBeNull();
    expect(focusedRow(), "the hidden page kept the focus of its row").toBeNull();

    await act(async () => steer.navigate?.(-1));
    expect(
      await screen.findByTestId("issue-column"),
      "the shell drew another column rather than the one it had kept"
    ).toBe(column);
    expect(
      document.querySelector('[data-testid="issue-column"] [role="tree"]'),
      "the outline was drawn again rather than kept through the fallback"
    ).toBe(tree);
    await act(nextFrame);
    await act(nextFrame);
    await waitFor(() =>
      expect(focusedRow(), "the page drawn again left the address's row").toBe(second.id)
    );
  } finally {
    await act(releaseAgents);
  }
});

test.each(["folding", "zoom"] as const)(
  "Back reopens an addressed row hidden by %s and follows the next address",
  async (hiddenBy) => {
    const reply = { ...readComment("reply-2", 3, second.id), issue_key: issue.key };
    const address = `/issues/${issue.key}/conversation?issue_page=new&comment=`;
    const releaseAgents = drawnAgainStubs("agents", [comment, second, reply]);
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    try {
      render(
        <QueryClientProvider client={client}>
          <MemoryRouter initialEntries={[`${address}${reply.id}`]}>
            <AuthGate />
            <Steer />
          </MemoryRouter>
        </QueryClientProvider>
      );
      const column = await screen.findByTestId("issue-column");
      const tree = column.querySelector('[role="tree"]');
      expect(tree, "the issue drew no outline").not.toBeNull();
      await waitFor(() => expect(focusedRow()).toBe(reply.id));

      const user = userEvent.setup({ document });
      if (hiddenBy === "folding") {
        await user.keyboard("{ArrowLeft}");
        expect(focusedRow()).toBe(second.id);
        await user.keyboard("{ArrowLeft}");
      } else {
        await user.keyboard("{Home}");
        expect(focusedRow()).toBe(comment.id);
        await user.keyboard(".");
        expect(column.querySelector("[data-crumb]"), "the reader did not zoom in").not.toBeNull();
      }
      const replyRow = `[data-node-row][data-node-id="${reply.id}"]`;
      expect(column.querySelector(replyRow), `${hiddenBy} left the addressed row drawn`).toBeNull();

      await act(async () => steer.navigate?.("/agents"));
      expect(
        document.querySelector('main [aria-busy="true"]'),
        "the shell drew no fallback while Agents was loading"
      ).not.toBeNull();
      await act(async () => steer.navigate?.(-1));
      const returned = await screen.findByTestId("issue-column");
      expect(returned).toBe(column);
      expect(returned.querySelector('[role="tree"]')).toBe(tree);
      await act(nextFrame);
      await act(nextFrame);
      expect(
        focusedRow(),
        `Back did not focus the row hidden by ${hiddenBy} (active: ${document.activeElement?.tagName})`
      ).toBe(reply.id);

      await act(async () => steer.navigate?.(`${address}${comment.id}`));
      await waitFor(() =>
        expect(focusedRow(), "the second navigation did not focus its own address").toBe(comment.id)
      );
    } finally {
      await act(releaseAgents);
    }
    await act(nextFrame);
    await act(nextFrame);
    expect(focusedRow(), "releasing the held page took focus from the second address").toBe(
      comment.id
    );
  }
);

for (const [failure, error, stays] of [
  ["with 502", new ApiError(502, { code: "BAD_GATEWAY", error: "no server" }), true],
  ["with 403", new ApiError(403, { code: "FORBIDDEN", error: "not yours" }), false],
] as const) {
  test(`a later read of the issue that fails ${failure} ${stays ? "leaves the page as it stands" : "takes the page away"}`, async () => {
    const releaseInbox = drawnAgainStubs("inbox");
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    const { queryKey } = issueQuery(issue.key, true);
    try {
      render(
        <QueryClientProvider client={client}>
          <MemoryRouter initialEntries={[`/issues/${issue.key}/conversation?issue_page=new`]}>
            <AuthGate />
          </MemoryRouter>
        </QueryClientProvider>
      );
      const column = await screen.findByTestId("issue-column");
      stubs.push(spyOn(api, "getIssue").mockRejectedValue(error));
      await act(() => client.invalidateQueries({ exact: true, queryKey }));
      await waitFor(() => expect(client.getQueryState(queryKey)?.status).toBe("error"));
      await act(nextFrame);
      expect(column.isConnected).toBe(stays);
    } finally {
      await act(releaseInbox);
    }
  });
}
