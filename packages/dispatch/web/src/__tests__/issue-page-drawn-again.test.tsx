import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, type NavigateFunction, useNavigate } from "react-router-dom";

import { api } from "../api/client";
import type { Comment, IssueDetails } from "../api/types";
import { AuthGate } from "../app";
import { stubReads } from "../features/issue-page/slots/stage-fixtures";
import { ROUTE_LOADERS } from "../route-table";
import { nextFrame } from "./frames";
import "../features/issue-page/IssuePage";
import "../features/issue-page/IssueOutlinePage";
import "../features/margin/Margin";

/**
 * The shell draws one Suspense fallback while a route's code loads (`app.tsx`), which hides the
 * page the reader is leaving rather than taking it away. A Back drawn before that code arrives
 * draws the same page again, with the tree it already held: the browser dropped the focus of the
 * row it had while it was hidden, and the shell put it on the page's main element. The issue
 * page opens on a row again there, as it does at a load. The browser row that meets this is
 * "the frame draws an icon rail, Details over the page and the Contents pane" in
 * `e2e/issue-page-d.e2e.ts`, whose Back follows a press on the rail's Dispatch link.
 */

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

/** The router's own navigation, for the link the reader follows and for their Back. */
const steer: { navigate?: NavigateFunction } = {};
function Steer(): null {
  steer.navigate = useNavigate();
  return null;
}

let stubs: { mockRestore(): void }[] = [];

afterEach(() => {
  cleanup();
  for (const stub of stubs) stub.mockRestore();
  stubs = [];
});

/** The node of the row the focus is in, or null where it is in none. */
function focusedRow(): string | null {
  return document.activeElement?.closest("[data-node-row]")?.getAttribute("data-node-id") ?? null;
}

/** The page's reads stubbed, with the code of the route at `holds` kept back so the shell hides
 *  the page under its fallback. Each row holds a route of its own: the loader keeps what it has
 *  loaded for the whole process. */
function drawnAgainStubs(holds: "agents" | "inbox"): PromiseWithResolvers<void> {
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
  api.whoAmI = async () => ({ event_head: "0", kind: "user", login: "alice" });
  api.listMyReplies = async () => ({ as_of: "", limit: 0, offset: 0, rows: [], total: 0 });
  api.getCredentialPending = async () => null;
  api.getAsksWaitingCount = async () => ({ count: 0 });
  api.getMyState = async () => ({});
  api.getMyAgentState = async () => ({});
  api.listAgents = async () => [];
  api.listProjects = async () => [];
  api.listIssues = async () => [];
  const code = Promise.withResolvers<void>();
  stubs = [
    ...stubReads(),
    // The Inbox's code, which the shell loads on demand (`route-data.ts`), held back for as long
    // as the row needs the page it is leaving to stand hidden under the shell's fallback.
    spyOn(ROUTE_LOADERS, holds).mockImplementation(async () => {
      await code.promise;
      return () => null;
    }),
    spyOn(api, "getIssue").mockResolvedValue(issue),
    spyOn(api, "listComments").mockResolvedValue([comment, second]),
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
  return code;
}

test("the issue page drawn again after the shell's fallback opens on a row again", async () => {
  const inboxCode = drawnAgainStubs("inbox");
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
    await waitFor(() => expect(focusedRow(), "the page opened on no row").toBe(comment.id), {
      timeout: 5_000,
    });

    // A key of the reader's ends the opening they are in, as `Shift+S` does in the browser row.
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
    await waitFor(
      () => expect(focusedRow(), "the page drawn again opened on no row").toBe(comment.id),
      { timeout: 5_000 }
    );
  } finally {
    await act(async () => inboxCode.resolve());
  }
});

test("the page drawn again at an address lands that row again, not the first", async () => {
  const inboxCode = drawnAgainStubs("agents");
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
    // The address names the SECOND row, so a placing that opens on the first one fails here.
    await waitFor(() => expect(focusedRow(), "the address took no row").toBe(second.id), {
      timeout: 5_000,
    });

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
    await waitFor(
      () => expect(focusedRow(), "the page drawn again left the address's row").toBe(second.id),
      { timeout: 5_000 }
    );
  } finally {
    await act(async () => inboxCode.resolve());
  }
});
