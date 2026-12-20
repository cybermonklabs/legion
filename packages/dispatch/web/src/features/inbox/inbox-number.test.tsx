import { afterEach, beforeAll, expect } from "bun:test";
import type { CredentialPendingResponse } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { statesOf } from "../../__tests__/registry-states";
import { test } from "../../__tests__/unmounting-test";
import { api } from "../../api/client";
import { AuthGate } from "../../app";
// The issue page is a lazy route of the app, and the margin a lazy part of the shell: they are
// loaded with the test file, so no row waits for their first compile.
import "../issue-page/IssuePage";
import "../margin/Margin";
import { issueDetails } from "../issue-page/decisions-filter/decisions-fixtures";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { COMPACT_VIEWPORT_QUERY } from "../shell/useDialog";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

/**
 * The Inbox number is one number from the one Inbox read (`GET /api/v2/me/inbox`): its
 * `counts.needs_you` - the asks waiting on the reader and their unread threads, agent
 * conversations among them - plus the credential requests awaiting their decision. Every place
 * that draws it draws that one number, and no place draws a second count of unread replies beside
 * it: not the compact header, and not the rail's Agents entry.
 *
 * The reads the number used to add up answer other numbers here (no ask waiting, no unread
 * thread, one unread agent reply), so a shell that still reads them draws another number, and a
 * second badge.
 */

const issue = issueDetails();

const originalApi = { ...api };
const originalMatchMedia = window.matchMedia;

afterEach(() => {
  cleanup();
  Object.assign(api, originalApi);
  window.matchMedia = originalMatchMedia;
});

function setViewport(width: number): void {
  window.matchMedia = ((query: string) =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: query === COMPACT_VIEWPORT_QUERY && width < 1280,
      media: query,
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
}

/** One credential request that still waits on the reader's decision. */
const ONE_CREDENTIAL_REQUEST = {
  pending: [{ id: "req-1", state: "pending" }],
} as unknown as CredentialPendingResponse;

/** The shell at `width` on an issue page, signed in as alice, with 3 asks waiting on her and 2
 *  unread threads, 1 of them an agent conversation, by the one read, and 1 credential request. */
function renderShellAt(width: number): void {
  setViewport(width);
  api.whoAmI = async () => ({ event_head: "0", kind: "user", login: "alice" });
  api.getMyInbox = async () => ({
    answer: {
      counts: {
        asks_waiting: 3,
        by_type: { approval: 1, decision: 1, question: 1, thread: 2 },
        needs_you: 5,
        threads_unread: 2,
      },
      items: [],
      total: 0,
    },
    asOf: "2026-12-20T00:00:00Z",
  });
  api.getCredentialPending = async () => ONE_CREDENTIAL_REQUEST;
  // What the reads the number used to add up answer: none of them makes 6.
  api.getAsksWaitingCount = async () => ({ count: 0 });
  api.listMyReplies = async (query) => ({
    as_of: "2026-12-20T00:00:00Z",
    limit: query.limit ?? 0,
    offset: 0,
    rows: [],
    total: 0,
  });
  api.getMyAgentState = async () => ({ planner: { unread_replies: 1 } });
  api.listIssues = async () => [];
  api.getMyState = async () => ({});
  api.getIssue = async () => issue;
  api.listProjects = async () => [];
  api.listIssueAsks = async () => [];
  api.listComments = async () => [];
  api.listAgents = async () => [];
  api.listAgentStates = statesOf(() => []);
  api.getIssueSubscribers = async () => [];
  api.listProjectArchitectureSources = async () => [];

  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={[`/issues/${issue.key}/children`]}>
        <AuthGate />
      </MemoryRouter>
    </QueryClientProvider>
  );
}

test("the rail draws the one read's number plus the credential request, and its Agents entry no count", async () => {
  renderShellAt(1440);

  const navigation = await screen.findByRole("navigation", { name: "Navigation" });
  await waitFor(() =>
    expect(within(navigation).getByRole("link", { name: /^Inbox/ })).toHaveAccessibleName(
      "Inbox 6"
    )
  );
  expect(within(navigation).getByRole("link", { name: /^Agents/ })).toHaveAccessibleName("Agents");
});

test("the compact header draws the same number on its one Inbox link, and no second count", async () => {
  renderShellAt(800);

  const inbox = await screen.findByRole("link", { name: /^Inbox/ });
  await waitFor(() => expect(inbox).toHaveAccessibleName("Inbox 6"));
  expect(screen.queryByRole("link", { name: /new repl/i })).toBeNull();
  expect(screen.queryByText(/new repl/i)).toBeNull();
});

test("the navigation drawer's rail draws the same number", async () => {
  const user = userEvent.setup();
  renderShellAt(800);

  await waitFor(() =>
    expect(screen.getByRole("link", { name: /^Inbox/ })).toHaveAccessibleName("Inbox 6")
  );
  await user.click(screen.getByRole("button", { name: "Open navigation" }));
  const navigation = await screen.findByRole("navigation", { name: "Navigation" });
  await waitFor(() =>
    expect(within(navigation).getByRole("link", { name: /^Inbox/ })).toHaveAccessibleName(
      "Inbox 6"
    )
  );
  expect(within(navigation).getByRole("link", { name: /^Agents/ })).toHaveAccessibleName("Agents");
});
