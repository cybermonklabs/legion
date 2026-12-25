import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, type NavigateFunction, useNavigate } from "react-router-dom";

import { api } from "../api/client";
import type { Comment, IssueDetails } from "../api/types";
import { AuthGate } from "../app";
import { nextFrame } from "./frames";
import "../features/issue-page/IssuePage";
import "../features/issue-page/IssueOutlinePage";
import "../features/margin/Margin";
import { stubReads } from "../features/issue-page/slots/stage-fixtures";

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
  children: [],
  closed_at: null,
  created_at: "2026-09-10T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  design_gates: [],
  due_date: null,
  external_links: [],
  key: "CORE-1",
  labels: [],
  last_seq: 0,
  number: 1,
  open_asks: [],
  progress: { tasks: null, children: null },
  parent: null,
  blocked_by: [],
  needs: [],
  assignee: null,
  claim: null,
  components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
  decisions_artifact_id: "",
  plan_artifact_id: "",
  primary_artifact_id: "",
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
  title: "Back focus",
  updated_at: "2026-09-10T00:00:00Z",
};

const comment = {
  author: { id: "alice", kind: "user" },
  body: "The first words.",
  created_at: "2026-09-10T00:00:01Z",
  id: "comment-1",
  issue_key: "CORE-1",
  replies: [],
  updated_at: "2026-09-10T00:00:01Z",
} as unknown as Comment;

const steer: { navigate?: NavigateFunction } = {};
function Steer(): null {
  steer.navigate = useNavigate();
  return null;
}

function setViewport(width: number): void {
  window.matchMedia = ((query: string) =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: query.includes("1280") && width < 1280,
      media: query,
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
}

let stubs: { mockRestore(): void }[] = [];

afterEach(() => {
  cleanup();
  for (const stub of stubs) stub.mockRestore();
  stubs = [];
});

function focusedRowId(): string | null {
  const row = document.activeElement?.closest("[data-node-row]") ?? null;
  return row === null ? null : row.getAttribute("data-node-id");
}

async function backFocusCase(away: string, acts: boolean): Promise<void> {
  setViewport(1440);
  api.whoAmI = async () => ({ event_head: "0", kind: "user", login: "alice" });
  api.listMyReplies = async () => ({ as_of: "", limit: 0, offset: 0, rows: [], total: 0 });
  api.getCredentialPending = async () => null;
  api.getAsksWaitingCount = async () => ({ count: 0 });
  api.getMyState = async () => ({});
  api.getMyAgentState = async () => ({});
  api.listAgents = async () => [];
  api.listProjects = async () => [];
  api.listIssues = async () => [];
  stubs = [
    ...stubReads(),
    spyOn(api, "getIssue").mockResolvedValue(issue),
    spyOn(api, "listComments").mockResolvedValue([comment]),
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
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={["/issues/CORE-1/conversation?issue_page=new"]}>
        <AuthGate />
        <Steer />
      </MemoryRouter>
    </QueryClientProvider>
  );

  await screen.findByTestId("issue-column");
  await act(nextFrame);
  await act(nextFrame);
  await waitFor(() => expect(focusedRowId(), "the page opened on no row").not.toBeNull());
  const opened = focusedRowId();

  if (acts) {
    const user = userEvent.setup({ document });
    await user.keyboard("{Shift>}S{/Shift}");
  }

  await act(async () => steer.navigate?.(away));
  await waitFor(() => expect(screen.queryByTestId("issue-column")).toBeNull());
  console.log(
    `away=${away} acts=${acts} issue page still drawn:`,
    document.querySelector("[data-issue-page]") !== null
  );

  await act(async () => steer.navigate?.(-1));
  await screen.findByTestId("issue-column");
  await act(nextFrame);
  await act(nextFrame);
  await act(nextFrame);
  console.log(
    `away=${away} acts=${acts} after back, focus:`,
    document.activeElement?.tagName,
    document.activeElement?.getAttribute("data-testid"),
    focusedRowId()
  );
  expect(focusedRowId(), "Back left the focus on no row").toBe(opened);
}

test("back from the Inbox with no reader act", async () => {
  await backFocusCase("/", false);
});

test("back from the Inbox after a reader act", async () => {
  await backFocusCase("/", true);
});
