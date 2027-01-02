import { afterEach, beforeAll, expect, spyOn } from "bun:test";
import type { CredentialPendingResponse } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { commentThreadPage } from "../../__tests__/comment-fixture";
import { statesOf } from "../../__tests__/registry-states";
import { test } from "../../__tests__/unmounting-test";
import { api, NetworkError } from "../../api/client";
import { AuthGate } from "../../app";
import "../issue-page/IssuePage";
import "../issue-page/NewIssueFrame";
import "../margin/Margin";
import { COMPACT_VIEWPORT_QUERY, MD_VIEWPORT_QUERY } from "../../hooks/useDialog";
import { issueDetails } from "../issue-page/issue-read-fixtures";
import { stubReads } from "../issue-page/slots/stage-fixtures";
import { warmMarkdownRenderer } from "../refs/markdown-engine";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const issue = issueDetails();
const DOCUMENT_ADDRESS = "/projects/CORE/documents/spec";

const originalApi = { ...api };
const originalMatchMedia = window.matchMedia;
const heldReads: { mockRestore(): void }[] = [];

afterEach(() => {
  cleanup();
  for (const read of heldReads.splice(0)) read.mockRestore();
  Object.assign(api, originalApi);
  window.matchMedia = originalMatchMedia;
});

function setViewport(width: number): void {
  window.matchMedia = ((query: string) =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches:
        (query === COMPACT_VIEWPORT_QUERY && width < 1280) ||
        (query === MD_VIEWPORT_QUERY && width >= 768),
      media: query,
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
}

const ONE_CREDENTIAL_REQUEST = {
  pending: [{ id: "req-1", state: "pending" }],
} as unknown as CredentialPendingResponse;

function renderShellAt(width: number, at = DOCUMENT_ADDRESS): void {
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
  api.listCommentThreads = async () => commentThreadPage([]);
  api.listAgents = async () => [];
  api.listAgentStates = statesOf(() => []);
  api.getIssueSubscribers = async () => ({ rows: [] });
  api.listProjectArchitectureSources = async () => [];
  api.getProjectArtifact = () =>
    Promise.reject(
      new NetworkError("/api/v1/projects/CORE/artifacts/spec", new TypeError("Failed to fetch"))
    );

  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={[at]}>
        <AuthGate />
      </MemoryRouter>
    </QueryClientProvider>
  );
}

function stubIssuePageReads(): void {
  heldReads.push(
    ...stubReads(),
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
    spyOn(api, "listIssueAskThreads").mockResolvedValue([]),
    spyOn(api, "listAskThreads").mockResolvedValue({ before: null, remaining: 0, threads: [] }),
    spyOn(api, "getIssueCollaborators").mockResolvedValue({
      agents: [],
      issue_key: issue.key,
      legion_registry: "ok",
      people: [],
    })
  );
}

test("the rail draws the one read's number plus the credential request, and its Agents entry no count", async () => {
  renderShellAt(1440);

  const navigation = await screen.findByRole("navigation", { name: "Navigation" });
  await waitFor(() =>
    expect(within(navigation).getByRole("link", { name: /^Inbox/ })).toHaveAccessibleName("Inbox 6")
  );
  expect(within(navigation).getByRole("link", { name: /^Agents/ })).toHaveAccessibleName("Agents");
});

test("at an issue's address, the icon rail draws the same number, and its Agents entry no count", async () => {
  stubIssuePageReads();
  renderShellAt(1440, `/issues/${issue.key}`);

  const rail = await screen.findByRole("navigation", { name: "App" });
  await waitFor(() =>
    expect(within(rail).getByRole("link", { name: /^Inbox/ })).toHaveAccessibleName("Inbox 6")
  );
  expect(within(rail).getByRole("link", { name: /^Agents/ })).toHaveAccessibleName("Agents");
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
    expect(within(navigation).getByRole("link", { name: /^Inbox/ })).toHaveAccessibleName("Inbox 6")
  );
  expect(within(navigation).getByRole("link", { name: /^Agents/ })).toHaveAccessibleName("Agents");
});
