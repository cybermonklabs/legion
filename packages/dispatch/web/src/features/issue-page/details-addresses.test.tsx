import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type { HandoffSummary } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import type { ReactNode } from "react";
import { MemoryRouter, type NavigateFunction, useLocation, useNavigate } from "react-router-dom";
import { commentThreadPage } from "../../__tests__/comment-fixture";
import { nextFrame } from "../../__tests__/frames";
import { answerRequests } from "../../__tests__/network";
import { statesOf } from "../../__tests__/registry-states";
import { api } from "../../api/client";
import { AuthGate } from "../../app";
import { DOCUMENT_SCROLL_ATTRIBUTE } from "../../hooks/useFootInset";
import { userPreferenceStorageKey } from "../../hooks/userPreference";
import { samplePage } from "../conversation-tree/tree-fixtures";
import { issueDetails } from "./issue-read-fixtures";
import "./IssuePage";
import "./NewIssueFrame";
import "../margin/Margin";
import "../plan/PlanPanel";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { DETAILS_ATTRIBUTE } from "./details-attribute";
import { holdUnseenWindow } from "./details-drawer-fixture";
import { KeepNewIssuePage } from "./new-page-parameter";
import { CONTROL_LABELS } from "./page-words";
import { stubReads } from "./slots/stage-fixtures";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const ISSUE = issueDetails();
const KEY = ISSUE.key;
const NEW = "?issue_page=new";
const DRAWER = userPreferenceStorageKey("alice", "issue.drawer");
const GROUPS = userPreferenceStorageKey("alice", "issue.property-groups");
const HANDOFF: HandoffSummary = {
  author: { id: "session-implementer", kind: "session", origin: { session_title: "Implementer" } },
  created_at: "2026-11-05T08:30:00Z",
  id: "67b59873-b628-4431-bb6a-75f762f5aee4",
  issue_key: KEY,
  phase: "test",
  version: 1,
};

const { happyDOM, innerWidth } = window as unknown as {
  happyDOM: { setViewport(size: { width: number }): void };
  innerWidth: number;
};

const restores: { mockRestore(): void }[] = [];
const held: { navigate?: NavigateFunction } = {};

afterEach(() => {
  cleanup();
  for (const stub of restores.splice(0)) stub.mockRestore();
  happyDOM.setViewport({ width: innerWidth });
  window.localStorage.removeItem(DRAWER);
  window.localStorage.removeItem(GROUPS);
});

function Where(): ReactNode {
  const { pathname, search } = useLocation();
  held.navigate = useNavigate();
  return <output data-testid="where">{`${pathname}${search}`}</output>;
}

function drawAt(width: number, at: string, issue = Promise.resolve(ISSUE)): QueryClient {
  happyDOM.setViewport({ width });
  window.dispatchEvent(new Event("resize"));
  restores.push(
    ...stubReads(),
    spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "alice" }),
    spyOn(api, "getInbox").mockResolvedValue([]),
    spyOn(api, "getCredentialPending").mockResolvedValue(null),
    spyOn(api, "listIssues").mockResolvedValue([]),
    spyOn(api, "getIssue").mockReturnValue(issue),
    spyOn(api, "getMyState").mockResolvedValue({
      [KEY]: { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 },
    }),
    spyOn(api, "listProjects").mockResolvedValue([]),
    spyOn(api, "listIssueAsks").mockResolvedValue([]),
    spyOn(api, "listComments").mockResolvedValue([]),
    spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage([])),
    spyOn(api, "listMyReplies").mockResolvedValue({
      as_of: "2026-11-05T00:00:00Z",
      limit: 0,
      offset: 0,
      rows: [],
      total: 0,
    }),
    spyOn(api, "listAgents").mockResolvedValue([]),
    spyOn(api, "listAgentStates").mockImplementation(statesOf(() => [])),
    spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] }),
    spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]),
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "listHandoffs").mockResolvedValue([HANDOFF]),
    spyOn(api, "getHandoffBodies").mockResolvedValue({ bodies: [], left: [] }),
    spyOn(api, "listIssueAskThreads").mockResolvedValue([]),
    spyOn(api, "listAskThreads").mockResolvedValue({ before: null, remaining: 0, threads: [] }),
    spyOn(api, "getIssueCollaborators").mockResolvedValue({
      agents: [],
      issue_key: KEY,
      legion_registry: "ok",
      people: [],
    })
  );
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[at]}>
        <KeepNewIssuePage>
          <AuthGate />
          <Where />
        </KeepNewIssuePage>
      </MemoryRouter>
    </QueryClientProvider>
  );
  return client;
}

const address = () => screen.getByTestId("where").textContent;
const details = () => screen.getByTestId("desktop-margin-shell");
const inDetails = (selector: string) =>
  document.querySelector<HTMLElement>(`aside[${DETAILS_ATTRIBUTE}] ${selector}`);
const history = () => inDetails('[data-testid="issue-history"]');
const collaborators = () => inDetails('[data-details-row="collaborators"] button');
const openTab = () => screen.getByRole("tab", { selected: true }).textContent ?? "";

async function bodyOpens(tab: RegExp): Promise<void> {
  await waitFor(() => expect(openTab()).toMatch(tab));
  expect(screen.queryByRole("tab", { name: "Activity" })).toBeNull();
  expect(screen.queryByRole("tab", { name: "Collaborators" })).toBeNull();
}

async function wholeHistory(what: string): Promise<void> {
  await waitFor(() => expect(history(), `${what} drew no history in Details`).not.toBeNull());
  expect(
    screen.queryByRole("button", { name: CONTROL_LABELS.show_history }),
    `${what} drew the newest history only`
  ).toBeNull();
}

async function historyReached(what: string): Promise<void> {
  await wholeHistory(what);
  await waitFor(() =>
    expect(document.activeElement, `${what} did not reach the history`).toBe(history())
  );
}

async function collaboratorsReached(what: string): Promise<void> {
  await waitFor(() =>
    expect(document.activeElement, `${what} did not reach the collaborators`).toBe(collaborators())
  );
}

test("a load of /collaborators leaves the focus with a reader who moved it before the issue was read", async () => {
  window.localStorage.setItem(DRAWER, "shut");
  const user = userEvent.setup();
  const read = Promise.withResolvers<typeof ISSUE>();
  drawAt(1440, `/issues/${KEY}/collaborators${NEW}`, read.promise);
  const reader = await screen.findByRole("link", { name: "Dispatch" });
  await waitFor(() => expect(document.querySelector("[data-issue-page]")).not.toBeNull());
  await user.tab();
  reader.focus();
  const moves: (string | null)[] = [];
  const moved = ({ target }: FocusEvent) =>
    moves.push(target instanceof HTMLElement ? target.textContent : null);
  document.addEventListener("focusin", moved);
  try {
    await act(async () => read.resolve(ISSUE));
    await bodyOpens(/^Dashboard/);
    await waitFor(() => expect(details()).not.toHaveAttribute("hidden"));
    await waitFor(() => expect(collaborators()).not.toBeNull());
    await act(() => new Promise((drawn) => setTimeout(drawn, 300)));
  } finally {
    document.removeEventListener("focusin", moved);
  }
  expect(moves, "the late address moved the reader's focus").toEqual([]);
  expect(document.activeElement).toBe(reader);
});

test.each([
  ["just after a load of /collaborators opened Details by itself keeps Details open", true],
  ["once that open was seen shuts Details", false],
] as const)("at 1024 px Shift+M pressed %s", async (when, open) => {
  const user = userEvent.setup();
  const unseenWindow = holdUnseenWindow();
  restores.push(unseenWindow);
  const read = Promise.withResolvers<typeof ISSUE>();
  drawAt(1024, `/issues/${KEY}/collaborators${NEW}`, read.promise);
  await waitFor(() =>
    expect(details(), "Details was open before the read").toHaveAttribute("hidden")
  );
  await act(async () => read.resolve(ISSUE));
  await waitFor(() =>
    expect(details(), "the load left Details shut").not.toHaveAttribute("hidden")
  );
  expect(unseenWindow.armed(), "the windows the load's open started").toBe(1);
  if (!open) unseenWindow.end();
  await user.keyboard("{Shift>}M{/Shift}");
  for (let frame = 0; frame < 4; frame += 1) await act(() => nextFrame());
  expect(details().hidden, `Shift+M pressed ${when}`).toBe(!open);
});

test.each([
  ["/activity", `/issues/${KEY}/activity${NEW}`, wholeHistory],
  ["/collaborators", `/issues/${KEY}/collaborators${NEW}`, collaboratorsReached],
] as const)(
  "a load of %s on the new page opens Details there over Dashboard, and keeps the address",
  async (what, at, reached) => {
    window.localStorage.setItem(DRAWER, "shut");
    drawAt(1440, at);
    await bodyOpens(/^Dashboard/);
    await waitFor(() => expect(details()).not.toHaveAttribute("hidden"));
    await reached(`a load of ${what}`);
    expect(address()).toBe(at);
  }
);

test("a load of /handoffs/<id> on the new page opens Details at the handoff in the history over Dashboard", async () => {
  window.localStorage.setItem(DRAWER, "shut");
  const at = `/issues/${KEY}/handoffs/${HANDOFF.id}${NEW}`;
  drawAt(1440, at);
  await bodyOpens(/^Dashboard/);
  await waitFor(() => expect(details()).not.toHaveAttribute("hidden"));
  await waitFor(() =>
    expect(inDetails(`[data-handoff-line="${HANDOFF.id}"]`), "no handoff in Details").not.toBeNull()
  );
  expect(address()).toBe(at);
});

test("a load of /steps on the new page opens Plan and leaves Details shut", async () => {
  window.localStorage.setItem(DRAWER, "shut");
  const at = `/issues/${KEY}/steps${NEW}`;
  drawAt(1440, at);
  await bodyOpens(/^Plan/);
  expect(details()).toHaveAttribute("hidden");
  expect(history(), "/steps drew the history in Details").toBeNull();
  expect(address()).toBe(at);
});

test.each([
  ["t v", "tv", "activity", historyReached],
  ["t o", "to", "collaborators", collaboratorsReached],
] as const)(
  "%s on Plan opens Details there with the focus and leaves Plan open; Back shuts Details and keeps Plan",
  async (what, keys, part, reached) => {
    window.localStorage.setItem(DRAWER, "shut");
    const user = userEvent.setup();
    drawAt(1440, `/issues/${KEY}/plan${NEW}`);
    await bodyOpens(/^Plan/);
    expect(details()).toHaveAttribute("hidden");
    await user.keyboard(keys);
    await waitFor(() => expect(details()).not.toHaveAttribute("hidden"));
    await reached(what);
    expect(address()).toBe(`/issues/${KEY}/${part}${NEW}`);
    expect(openTab()).toMatch(/^Plan/);

    act(() => held.navigate?.(-1));
    await waitFor(() =>
      expect(details(), `Back after ${what} left Details open`).toHaveAttribute("hidden")
    );
    expect(address()).toBe(`/issues/${KEY}/plan${NEW}`);
    expect(openTab()).toMatch(/^Plan/);
  }
);

test("t o right after a load, with Details and People shut, opens People and leaves Details open at the collaborators", async () => {
  window.localStorage.setItem(DRAWER, "shut");
  window.localStorage.setItem(GROUPS, "people");
  const user = userEvent.setup();
  drawAt(1440, `/issues/${KEY}/plan${NEW}`);
  await bodyOpens(/^Plan/);
  expect(details()).toHaveAttribute("hidden");
  await user.keyboard("to");
  await waitFor(() => expect(address()).toBe(`/issues/${KEY}/collaborators${NEW}`));
  await collaboratorsReached("t o");
  for (let frame = 0; frame < 4; frame += 1) await act(() => nextFrame());
  expect(details(), "t o shut Details again").not.toHaveAttribute("hidden");
  expect(document.activeElement, "t o left the collaborators").toBe(collaborators());
});

test("t v and t o keep ?conversation=tree, so the body under Details keeps the tree", async () => {
  window.localStorage.setItem(DRAWER, "shut");
  answerRequests(http.get("/api/v2/issues/:key/tree", () => Response.json(samplePage())));
  const user = userEvent.setup();
  drawAt(1440, `/issues/${KEY}/plan?conversation=tree&issue_page=new`);
  await bodyOpens(/^Plan/);
  await user.keyboard("tv");
  await historyReached("t v");
  expect(address()).toBe(`/issues/${KEY}/activity?conversation=tree&issue_page=new`);
  await user.keyboard("to");
  await collaboratorsReached("t o");
  expect(address()).toBe(`/issues/${KEY}/collaborators?conversation=tree&issue_page=new`);
  expect(openTab()).toMatch(/^Plan/);
});

test("Back from an address that found Details open leaves it open", async () => {
  const user = userEvent.setup();
  drawAt(1440, `/issues/${KEY}/plan${NEW}`);
  await bodyOpens(/^Plan/);
  await waitFor(() => expect(details()).not.toHaveAttribute("hidden"));
  await user.keyboard("tv");
  await historyReached("t v");
  act(() => held.navigate?.(-1));
  await waitFor(() => expect(address()).toBe(`/issues/${KEY}/plan${NEW}`));
  expect(details()).not.toHaveAttribute("hidden");
  expect(openTab()).toMatch(/^Plan/);
});

test("a load of /activity at a phone's width opens the Details sheet at the history over Dashboard", async () => {
  drawAt(390, `/issues/${KEY}/activity${NEW}`);
  await waitFor(() => expect(history(), "no history in the Details sheet").not.toBeNull());
  await waitFor(() => expect(details()).not.toHaveAttribute("hidden"));
  expect(screen.getByRole("tabpanel", { hidden: true, name: "Dashboard" })).toBeDefined();
});

test.each([
  ["/activity", "Activity"],
  ["/collaborators", "Collaborators"],
] as const)("today's page still opens %s as its own tab", async (what, tab) => {
  drawAt(1440, `/issues/${KEY}${what}`);
  await screen.findByRole("tab", { name: tab, selected: true });
});

test.each([
  ["the new page", `/issues/${KEY}/plan${NEW}`, true],
  ["today's page", `/issues/${KEY}/plan`, false],
] as const)(
  "on %s the body column beside the docked Details holds the foot's end room",
  async (_, at, holds) => {
    drawAt(1440, at);
    const body = await screen.findByTestId("issue-body");
    expect(body.hasAttribute(DOCUMENT_SCROLL_ATTRIBUTE)).toBe(holds);
    expect(body.classList.contains("xl:pb-6")).toBe(holds);
  }
);

test("the address of Graph opens it on the new page alone: today's page, which has no way to it, says that the page is not found", async () => {
  answerRequests(http.get("/api/v2/issues/:key/tree", () => Response.json(samplePage())));
  drawAt(1440, `/issues/${KEY}/graph`);
  expect(await screen.findByText(/not found/iu)).toBeDefined();
  expect(document.querySelector("#issue-graph-panel")).toBeNull();
  cleanup();
  drawAt(1440, `/issues/${KEY}/graph${NEW}`);
  expect(await screen.findByRole("tree", { name: "Graph" })).toBeDefined();
});

test("on a narrow screen Graph has the page's Outline button, as the other tabs with the tree have", async () => {
  answerRequests(http.get("/api/v2/issues/:key/tree", () => Response.json(samplePage())));
  drawAt(390, `/issues/${KEY}/graph${NEW}`);
  expect(await screen.findByRole("tree", { name: "Graph" })).toBeDefined();
  expect(screen.getByRole("button", { name: CONTROL_LABELS.outline })).toBeDefined();
});
