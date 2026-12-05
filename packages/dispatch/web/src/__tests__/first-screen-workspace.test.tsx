import { beforeAll, expect, jest, type Mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import { BrowserRouter } from "react-router-dom";

import { api } from "../api/client";
import { liveSocketFor } from "../api/live-socket";
import type { Agent, MessageRead } from "../api/types";
import { AuthGate } from "../app";
import { LIVE_FRONT, LIVE_TURN_CONTENT } from "../lib/browser-timing-live";
import { identifyBrowserUser, observeBrowserTimings } from "../lib/browser-timings";
import * as rum from "../lib/rum";
import { TIMING_MARK } from "../lib/timing-contract";
import { realClock } from "./fake-clock";
import { installFakeLiveSockets } from "./live-socket-harness";
import { messageCorrectionFields } from "./message-fixture";
import { answerAgentStates } from "./send-answers";
// The live view's page and the margin are lazy parts of the shell. They load with the file, so no
// row waits for their first compile or sees it land outside `act`.
import "../features/agent-view/AgentConversationPage";
import "../features/margin/Margin";
import { warmMarkdownRenderer } from "../features/refs/markdown-engine";

// R1 times the live view's first screen from the start of the navigation that opened it
// (dispatch://LINUX-2409/comment/1e7ebd20-103e-4ee6-a2fe-a97588505a39). The Agent workspace
// address (`/agents/workspace`) opens the live view too: the workspace replaces its own address
// with the live view's in a layout effect, before or after the app starts the workspace's visit.
// The live view's first screen is still timed from the load or the press that opened the
// workspace, and it sends one first-screen mark. In both rows below no right pane is stored, so
// the workspace knows its session in its first commit and replaces the address before the app
// starts the workspace's visit.

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const LOGIN = "alice";
const SESSION = "01a0e090-4848-7473-acc5-fc96e6a646d3";
const LIVE_PATH = `/agents/${SESSION}/live`;
const OPEN_KEY = `dispatch.agents.open:${LOGIN}`;
const LAST_LIVE_KEY = `dispatch.agents.last-live:${LOGIN}`;
// `FIRST_SCREEN_TARGETS.live` in lib/browser-timings.ts: the front live view's drawn turn.
const LIVE_CONTENT = `#main-content ${LIVE_FRONT} ${LIVE_TURN_CONTENT}`;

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
    replies: [
      {
        ...messageCorrectionFields(),
        author: { id: SESSION, kind: "session" },
        body: "Done: it is at /dash.",
        broadcast_id: null,
        created_at: "2026-09-27T21:20:28Z",
        deliveries: [],
        id: "r1",
        in_reply_to: "m1",
        issue_key: null,
        reply_block: null,
        target: `session:${SESSION}`,
      },
    ],
  },
];

interface TimedShell {
  readonly mark: Mock<typeof rum.rumMark>;
  readonly startView: Mock<typeof rum.startRumView>;
  /** Delivers Chromium's Element Timing entry for `element`, painted at `renderTime`. */
  readonly paint: (element: Element, renderTime: number) => void;
}

/**
 * Runs `body` against the real shell under `BrowserRouter`, loaded at `at` in this tab, with one
 * session open in the workspace and RUM tracking on. Each row starts a page with
 * `observeBrowserTimings`, at `at` and with its real window listeners, as `main.tsx` does before
 * the first render: the page's first visit is the row's first visit, in whatever order rows run.
 * Every timer is on the fake clock, so the first-screen watcher's 15 s limit counts no real time.
 */
async function onTimedShell(at: string, body: (shell: TimedShell) => Promise<void>) {
  const originalURL = location.href;
  const hidden = Object.getOwnPropertyDescriptor(document, "hidden");
  const observer = Object.getOwnPropertyDescriptor(globalThis, "PerformanceObserver");
  const matchMedia = window.matchMedia;
  const liveViewsReport = window.__dispatchLiveViews;
  const sockets = installFakeLiveSockets();
  const spies: { mockRestore: () => void }[] = [];
  const listeners: Parameters<typeof window.addEventListener>[] = [];
  let queryClient: QueryClient | undefined;

  let notify: ((list: { getEntries: () => unknown[] }) => void) | undefined;
  class ElementObserver {
    static readonly supportedEntryTypes = ["element"];
    constructor(callback: (list: { getEntries: () => unknown[] }) => void) {
      notify = callback;
    }
    observe() {}
    takeRecords() {
      return [];
    }
  }

  jest.useFakeTimers();
  try {
    const mark = spyOn(rum, "rumMark").mockImplementation(() => {});
    const startView = spyOn(rum, "startRumView").mockImplementation(() => {});
    spies.push(
      spyOn(rum, "rumTracking").mockReturnValue(true),
      // The first answer of this page load: the load is still the first visit.
      spyOn(rum, "setRumUser").mockReturnValue("navigation"),
      mark,
      startView,
      spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: LOGIN }),
      spyOn(api, "getCredentialPending").mockResolvedValue(null),
      spyOn(api, "getInbox").mockResolvedValue([]),
      spyOn(api, "getMyAgentState").mockResolvedValue({}),
      spyOn(api, "getMyState").mockResolvedValue({}),
      spyOn(api, "listAgentMessages").mockResolvedValue(conversation),
      spyOn(api, "listAgents").mockResolvedValue([agent]),
      spyOn(api, "listIssues").mockResolvedValue([]),
      spyOn(api, "listMyReplies").mockImplementation(async (query) => ({
        as_of: "2026-10-12T00:00:00Z",
        limit: query.limit ?? 0,
        offset: 0,
        rows: [],
        total: 0,
      })),
      spyOn(api, "listProjects").mockResolvedValue([]),
      // The front live view marks the session's reply read.
      answerAgentStates().mockImplementation(async (_session, input) => ({
        read_through: input.read_through ?? undefined,
        unread_replies: 0,
      }))
    );
    // A desktop window: no media query of the shell matches, so the sidebar is the rail.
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
    Object.defineProperty(document, "hidden", { configurable: true, value: false });
    Object.defineProperty(globalThis, "PerformanceObserver", {
      configurable: true,
      value: ElementObserver,
    });
    window.sessionStorage.setItem(OPEN_KEY, JSON.stringify([SESSION]));
    history.replaceState(null, "", at);

    const addListener = window.addEventListener.bind(window);
    const listen = spyOn(window, "addEventListener").mockImplementation(
      (...args: Parameters<typeof window.addEventListener>) => {
        listeners.push(args);
        addListener(...args);
      }
    );
    try {
      observeBrowserTimings();
    } finally {
      listen.mockRestore();
    }

    queryClient = new QueryClient({
      defaultOptions: { queries: { gcTime: 0, retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    render(
      <QueryClientProvider client={queryClient}>
        <BrowserRouter>
          <AuthGate />
        </BrowserRouter>
      </QueryClientProvider>
    );

    await body({
      mark,
      paint: (element, renderTime) => {
        // The entry arrives after its paint.
        const now = spyOn(performance, "now").mockReturnValue(renderTime + 10);
        try {
          notify?.({
            getEntries: () => [
              {
                element,
                identifier: element.getAttribute("elementtiming"),
                renderTime,
              },
            ],
          });
        } finally {
          now.mockRestore();
        }
      },
      startView,
    });
  } finally {
    cleanup();
    if (queryClient !== undefined) liveSocketFor(queryClient).close();
    identifyBrowserUser(undefined);
    for (const args of listeners) window.removeEventListener(...args);
    realClock();
    for (const spy of spies.splice(0)) spy.mockRestore();
    sockets.restore();
    window.matchMedia = matchMedia;
    if (hidden === undefined) Reflect.deleteProperty(document, "hidden");
    else Object.defineProperty(document, "hidden", hidden);
    if (observer === undefined) Reflect.deleteProperty(globalThis, "PerformanceObserver");
    else Object.defineProperty(globalThis, "PerformanceObserver", observer);
    window.sessionStorage.removeItem(OPEN_KEY);
    window.sessionStorage.removeItem(LAST_LIVE_KEY);
    window.__dispatchLiveViews = liveViewsReport;
    history.replaceState(null, "", originalURL);
  }
}

function firstScreenMarks(mark: TimedShell["mark"]) {
  return mark.mock.calls.filter(([name]) => name === TIMING_MARK.firstScreen);
}

/** The front live view's drawn turn, once the workspace has replaced its address with the live
 *  view's. */
async function liveContent(): Promise<Element> {
  const content = await waitFor(() => {
    const drawn = document.querySelector(LIVE_CONTENT);
    expect(drawn).not.toBeNull();
    return drawn as Element;
  });
  expect(location.pathname).toBe(LIVE_PATH);
  return content;
}

test("a load of the Agent workspace address times the live view from the load", async () => {
  await onTimedShell("/agents/workspace", async ({ mark, paint, startView }) => {
    const content = await liveContent();
    expect(startView).toHaveBeenLastCalledWith("/agents/:sessionId/live");
    expect(firstScreenMarks(mark)).toEqual([]);

    paint(content, 640);

    expect(firstScreenMarks(mark)).toEqual([
      [TIMING_MARK.firstScreen, { duration_ms: 640 - 0, render_source: "element" }],
    ]);
  });
});

test("a press of the sidebar's Agent workspace link times the live view from the press", async () => {
  await onTimedShell("/", async ({ mark, paint }) => {
    const sidebar = await screen.findByRole("navigation", { name: "Navigation" });
    const link = await within(sidebar).findByRole("link", { name: "Agent workspace" });
    const pressedAt = 2_000;
    const press = new MouseEvent("click", { bubbles: true, button: 0, cancelable: true });
    // The window's capture listener records only a trusted press.
    Object.defineProperty(press, "isTrusted", { value: true });
    Object.defineProperty(press, "timeStamp", { value: pressedAt });
    // The live view the press opens reads its session at once: those reads answer inside `act`.
    await act(async () => {
      link.dispatchEvent(press);
    });
    const content = await liveContent();
    expect(firstScreenMarks(mark)).toEqual([]);

    paint(content, pressedAt + 90);

    expect(firstScreenMarks(mark)).toEqual([
      [TIMING_MARK.firstScreen, { duration_ms: 90, render_source: "element" }],
    ]);
  });
});
