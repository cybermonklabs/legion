import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import type { Agent, Comment, IssueDetails, MessageRead } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import { http } from "msw";
import { BrowserRouter } from "react-router-dom";
import { ApiError, api } from "../api/client";
import { liveSocketFor } from "../api/live-socket";
import { AuthGate } from "../app";
import { DocumentRuntime } from "../features/doc/runtime";
import { comment, issue, specArtifact } from "../features/margin/margin-fixture";
import { commentThreadPage } from "./comment-fixture";
import { fakeDocumentRuntime } from "./document-runtime";
import { realClock } from "./fake-clock";
import { answerIssuePageReads } from "./issue-page-reads";
import { installFakeLiveSockets } from "./live-socket-harness";
import { messageCorrectionFields } from "./message-fixture";
import { answerRequests } from "./network";
import { answerRegistry } from "./registry-states";
import { answerAgentStates } from "./send-answers";
import "../features/agent-view/AgentConversationPage";
import "../features/issue-page/IssuePage";
import "../features/issue-page/NewIssueFrame";
import "../features/margin/Margin";
import type { IssuePageChoice } from "../features/issue-page/stored-choice";
import { warmMarkdownRenderer } from "../features/refs/markdown-engine";
import { userPreferenceStorageKey } from "../hooks/userPreference";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const LOGIN = "alice";
const SESSION = "01a0e090-4848-7473-acc5-fc96e6a646d3";
const OPEN_KEY = `dispatch.agents.open:${LOGIN}`;
const PAGE_KEY = userPreferenceStorageKey(LOGIN, "issue.page");
const LAST_LIVE_KEY = `dispatch.agents.last-live:${LOGIN}`;

const owner: IssueDetails = {
  ...issue,
  artifacts: [{ ...specArtifact, id: "artifact-2", issue_key: "CORE-2", ref_key: "CORE-2/spec" }],
  key: "CORE-2",
  number: 2,
  primary_artifact_id: "artifact-2",
  title: "Own the comment",
};

const ownedComment: Comment = { ...comment, anchor: null, id: "comment-2", issue_key: "CORE-2" };

const agent: Agent = {
  capabilities: ["aside", "btw", "steer"],
  dir: "/workspaces/legion",
  host: "planner-host",
  last_activity: null,
  last_seen: Date.now(),
  machine_id: "planner-host",
  open_asks: 0,
  roles: [],
  session_id: SESSION,
  state: "running",
  title: "Planner",
};

const conversation: MessageRead[] = [
  {
    message: {
      ...messageCorrectionFields(),
      author: { id: LOGIN, kind: "user" },
      body: "Where is the dashboard?",
      broadcast_id: null,
      created_at: "2026-09-27T21:16:15Z",
      deliveries: [],
      id: "m1",
      in_reply_to: null,
      issue_key: null,
      reply_block: null,
      target: `session:${SESSION}`,
    },
    replies: [],
  },
];

interface Held {
  readonly comments: readonly Comment[];
  readonly commentRead: Promise<void>;
  readonly page: IssuePageChoice;
}

const PAGES: { landed: string; named: string; page: IssuePageChoice }[] = [
  { landed: `/issues/CORE-2/comments/${ownedComment.id}`, named: "today's page", page: "tabs" },
  { landed: `/issues/CORE-2/threads/${ownedComment.id}`, named: "the new page", page: "outline" },
];

async function onShell(at: string, body: () => Promise<void>, held: Held) {
  const originalURL = location.href;
  const matchMedia = window.matchMedia;
  const liveViewsReport = window.__dispatchLiveViews;
  const sockets = installFakeLiveSockets();
  const spies: { mockRestore: () => void }[] = [];
  let queryClient: QueryClient | undefined;

  jest.useFakeTimers();
  try {
    spies.push(
      spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: LOGIN }),
      spyOn(api, "getCredentialPending").mockResolvedValue(null),
      spyOn(api, "getInbox").mockResolvedValue([]),
      spyOn(api, "getMyAgentState").mockResolvedValue({}),
      spyOn(api, "getMyState").mockResolvedValue({}),
      spyOn(api, "listAgentMessages").mockResolvedValue(conversation),
      ...Object.values(answerRegistry([agent])),
      spyOn(api, "listIssues").mockResolvedValue([]),
      spyOn(api, "listMyReplies").mockImplementation(async (query) => ({
        as_of: "2026-10-12T00:00:00Z",
        limit: query.limit ?? 0,
        offset: 0,
        rows: [],
        total: 0,
      })),
      spyOn(api, "listProjects").mockResolvedValue([]),
      answerAgentStates().mockImplementation(async (_session, input) => ({
        read_through: input.read_through ?? undefined,
        unread_replies: 0,
      })),
      spyOn(api, "getIssue").mockImplementation(async (key) => {
        const found = [issue, owner].find((each) => each.key === key);
        if (found === undefined) throw new Error(`no row holds the issue ${key}`);
        return found;
      }),
      spyOn(api, "getIssueEvents").mockResolvedValue([]),
      spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] }),
      spyOn(api, "listComments").mockResolvedValue([]),
      spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage([])),
      spyOn(api, "listHandoffs").mockResolvedValue([]),
      spyOn(api, "listIssueAsks").mockResolvedValue([]),
      spyOn(api, "listIssueAskThreads").mockResolvedValue([]),
      spyOn(api, "listIssueMessages").mockResolvedValue([]),
      spyOn(api, "getComment").mockImplementation(async (id) => {
        await held.commentRead;
        const found = held.comments.find((each) => each.id === id);
        if (found === undefined) {
          throw new ApiError(404, { code: "COMMENT_NOT_FOUND", error: `no comment ${id}` });
        }
        return { comment: found, replies: [] };
      })
    );
    const none = { before: null, remaining: 0, threads: [] };
    const missing = () => Response.json({ error: "not found" }, { status: 404 });
    answerRequests(
      http.get("/api/v1/issues/:key/asks", () => Response.json(none)),
      http.get("/api/v1/issues/:key/messages", () => Response.json(none)),
      http.get("/api/v1/asks/:id", missing),
      http.get("/api/v1/issues/:key/messages/:id", missing),
      http.get("/api/v1/handoffs/:id", missing)
    );
    answerIssuePageReads(
      (id) => [issue, owner].flatMap((each) => each.artifacts ?? []).find((each) => each.id === id),
      () => undefined
    );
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
    window.localStorage.setItem(PAGE_KEY, held.page);
    window.sessionStorage.setItem(OPEN_KEY, JSON.stringify([agent.session_id]));
    history.replaceState(null, "", at);

    queryClient = new QueryClient({
      defaultOptions: { queries: { gcTime: 0, retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    const documents = fakeDocumentRuntime();
    render(
      <QueryClientProvider client={queryClient}>
        <DocumentRuntime.Provider value={documents.runtime}>
          <BrowserRouter>
            <AuthGate />
          </BrowserRouter>
        </DocumentRuntime.Provider>
      </QueryClientProvider>
    );

    await body();
    expect(document.querySelector("[data-issue-page]") !== null).toBe(held.page === "outline");
  } finally {
    cleanup();
    if (queryClient !== undefined) liveSocketFor(queryClient).close();
    realClock();
    for (const spy of spies.splice(0)) spy.mockRestore();
    sockets.restore();
    window.matchMedia = matchMedia;
    window.localStorage.removeItem(PAGE_KEY);
    window.sessionStorage.removeItem(OPEN_KEY);
    window.sessionStorage.removeItem(LAST_LIVE_KEY);
    window.__dispatchLiveViews = liveViewsReport;
    history.replaceState(null, "", originalURL);
  }
}

async function issueTitle(landed: IssueDetails, address: string): Promise<Element> {
  const title = await waitFor(() => {
    const main = document.getElementById("main-content");
    expect(main).not.toBeNull();
    return within(main as HTMLElement).getByRole("heading", { level: 1, name: landed.title });
  });
  expect(`${location.pathname}${location.search}`).toBe(address);
  return title;
}

test.each(PAGES)(
  "on $named an item's link under another issue's key, its read answering after the reader's key, leaves the focus on their control",
  async ({ landed, named, page }) => {
    const read = Promise.withResolvers<void>();
    await onShell(
      `/issues/CORE-1/comments/${ownedComment.id}`,
      async () => {
        await waitFor(() => expect(api.getComment).toHaveBeenCalledWith(ownedComment.id));
        const control = screen.getByRole("link", { name: "Skip to content" });
        act(() => {
          control.focus();
          control.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "Shift" }));
        });
        expect(document.activeElement).toBe(control);

        await act(async () => read.resolve());
        await issueTitle(owner, landed);
        expect(
          document.activeElement,
          `${named} took the focus from the reader's control as it went to the owner issue`
        ).toBe(control);
      },
      { commentRead: read.promise, comments: [ownedComment], page }
    );
  }
);

test.each(PAGES)(
  "on $named an item's link under another issue's key, its read answering before the reader acts, lands on main",
  async ({ landed, named, page }) => {
    const read = Promise.withResolvers<void>();
    await onShell(
      `/issues/CORE-1/comments/${ownedComment.id}`,
      async () => {
        await waitFor(() => expect(api.getComment).toHaveBeenCalledWith(ownedComment.id));
        expect(document.activeElement).toBe(document.body);

        await act(async () => read.resolve());
        await issueTitle(owner, landed);
        expect(
          document.getElementById("main-content")?.contains(document.activeElement),
          `${named} left the focus off main as it went to the owner issue`
        ).toBe(true);
      },
      { commentRead: read.promise, comments: [ownedComment], page }
    );
  }
);
