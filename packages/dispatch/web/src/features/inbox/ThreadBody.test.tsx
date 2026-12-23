import { afterEach, beforeAll, expect, jest, spyOn } from "bun:test";
import type { AgentConversationRead } from "@legion/contracts";
import { NO_ROUTE_ROLLING_RELEASE_MESSAGE } from "@legion/contracts/dispatch-api-constants";
import { DISPATCH_TIMING_GET_ROUTES } from "@legion/contracts/dispatch-api-limits";
import { settled } from "@legion/test-fixtures/wait";
import {
  focusManager,
  hashKey,
  notifyManager,
  QueryClient,
  QueryClientProvider,
  QueryObserver,
} from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Profiler, type ReactNode, useLayoutEffect } from "react";
import { MemoryRouter } from "react-router-dom";
import { appQueryClient } from "../../__tests__/app-query-client";
import { signedInAsReader } from "../../__tests__/draft-matrix-fixture";
import { jump, onFakeClock, onRealTurns, settle } from "../../__tests__/fake-clock";
import { elementPaint, mockFirstScreen } from "../../__tests__/first-screen-timing";
import { holdFrames, nextFrame } from "../../__tests__/frames";
import {
  dwellOn,
  type IntersectionControl,
  installIntersectionObserver,
} from "../../__tests__/intersection-observer";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { stepPageTasks } from "../../__tests__/page-tasks";
import { stateRow, statesOf } from "../../__tests__/registry-states";
import { answerAgentStates, answerThreadReads } from "../../__tests__/send-answers";
import { test } from "../../__tests__/unmounting-test";
import { ApiError, api, notOfferedYetError } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import {
  agentConversationQuery,
  agentMessagesQuery,
  inboxThreadsQuery,
  issueQuery,
  userAgentStateQuery,
} from "../../api/queries";
import {
  MIN_REFETCH_INTERVAL_MS,
  refreshQueries,
  trackQueryFetches,
} from "../../api/query-refresh";
import type {
  Agent,
  Comment,
  CommentRead,
  DispatchEvent,
  IssueDetails,
  Message,
  MessageRead,
  MyReplyRow,
  MyReplyThreadRow,
  ReferenceQuestions,
  UserAgentState,
} from "../../api/types";
import {
  beginNamedPress,
  holdFirstScreenWithoutContent,
  identifyBrowserUser,
  observeBrowserTimings,
  startBrowserVisit,
} from "../../lib/browser-timings";
import { INBOX_OPEN_TEXT_BOX_ATTRIBUTE, inboxOpenPrefix } from "../../lib/inbox-open-end";
import { InboxOpenGenerationContext, InboxOpenPaintScope } from "../../lib/inbox-open-paint";
import { thePageLeftItThere } from "../../lib/readers-offset";
import { INBOX_OPEN_NAMING_ATTRIBUTE } from "../../lib/timing-contract";
import { messageDeliveryFields } from "../agents/delivery-fixture";
import { composerNameOf } from "../conversation/composer-names";
import { unsentDraftsOf } from "../conversation/unsent-drafts";
import { agentStatesQuery } from "../refs/agent-registry";
import {
  BYLINE_LINK_GROUP,
  BYLINE_TAIL_ATTRIBUTE,
  WRAPPING_NAME_CLASS,
} from "../refs/byline-classes";
import { MarkdownBody } from "../refs/MarkdownBody";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { MERMAID_PENDING_ATTRIBUTE, resetMermaidDiagrams } from "../refs/mermaid-diagrams";
import { AddOnWorker, addOnAnswers } from "../refs/painted-holders-fixture";
import {
  type InstalledParseWorker,
  installFakeParseWorker,
  restoreParseWorker,
} from "../refs/parse-worker-fixture";
import {
  MarginReadTogether,
  PageReadTogether,
  usePageReadsPending,
} from "../refs/reference-reads-together";
import { commentQuery, useReferenceQuery } from "../refs/reference-target";
import { WHOLE_TEXT } from "../refs/task-comments";
import { KeymapProvider } from "../shell/KeymapProvider";
import { useKeymapScope } from "../shell/keymap";
import { queryScreenState } from "../shell/useQueriesOnScreen";
import { userPreferenceStorageKey } from "../shell/userPreference";
import { OrderPicker } from "../threads/order-picker-fixture";
import { useSelectionBarKeys } from "../threads/quote-reply";
import { agentRow, plannerAgentRow, seedUnread } from "../threads/replies-fixture";
import { SelectedWordsBar } from "../threads/SelectedWordsBar";
import * as layout from "../threads/thread-layout";
import { AskCard } from "./AskCard";
import { answeredAsk, thread as askRead } from "./ask-card-fixture";
import { InboxOpenContext, type InboxOpenTiming } from "./inbox-open-timing";
import { renderInbox, rowIds, shortRow } from "./inbox-page-fixture";
import { ThreadBody, threadSendKey } from "./ThreadBody";
import { ThreadRowCard } from "./ThreadRowCard";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** Every API mock a test installed, restored after it. */
const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
  for (const mock of restores.splice(0)) {
    mock.mockRestore();
  }
  window.localStorage.clear();
});

function spy<K extends keyof typeof api>(name: K, value: unknown) {
  const mocked = spyOn(api, name).mockResolvedValue(value as never);
  restores.push(mocked);
  return mocked;
}

function serveCommentThread([comment, ...replies]: [Comment, ...Comment[]]) {
  const read = spyOn(api, "getComment").mockResolvedValue({ comment, replies });
  restores.push(read);
  return read;
}

function listed(agents: Agent[]): void {
  restores.push(
    spyOn(api, "listAgents").mockResolvedValue(agents),
    spyOn(api, "listAgentStates").mockImplementation(statesOf(agents))
  );
}

const session: Agent = {
  capabilities: ["steer", "btw"],
  dir: "/work",
  host: "box",
  last_activity: "2026-10-12T00:00:00Z",
  last_seen: Date.now(),
  machine_id: "box",
  open_asks: 0,
  roles: [],
  session_id: "planner",
  state: "live",
  title: "Planner",
};

function message(id: string, body: string, overrides: Partial<Message> = {}): Message {
  return {
    author: { id: "alice", kind: "user" },
    body,
    broadcast_id: null,
    created_at: "2026-10-12T00:00:00Z",
    deliveries: [],
    ...messageCorrectionFields(),
    id,
    in_reply_to: null,
    issue_key: null,
    reply_block: null,
    target: "session:planner",
    ...overrides,
  };
}

function commentRow(overrides: Partial<MyReplyThreadRow> = {}): MyReplyThreadRow {
  return {
    issue: { key: "CORE-1", title: "Fix the thing" },
    kind: "comment",
    read_through: "2026-10-12T00:30:00Z",
    ref: "/issues/CORE-1?comment=comment-1",
    reply: {
      author: { id: "bob", kind: "user" },
      created_at: "2026-10-12T01:00:00Z",
      first_line: "Agreed.",
      id: "comment-2",
      kind: "reply",
    },
    subject: "The retry budget",
    thread_id: "comment-1",
    unread: true,
    unread_count: 1,
    version: 1,
    priority_from: null,
    resolved_priority: null,
    ...overrides,
  };
}

function comment(id: string, body: string, overrides: Partial<Comment> = {}): Comment {
  return {
    anchor: null,
    answers: null,
    artifact_id: null,
    ask_id: null,
    author: { id: "alice", kind: "user" },
    body,
    created_at: "2026-10-12T00:00:00Z",
    deleted_at: null,
    deleted_by: null,
    deliveries: [],
    edited_at: null,
    id,
    issue_key: "CORE-1",
    mentions: [],
    reply_block: null,
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
    ...overrides,
  };
}

function renderCard(
  thread: MyReplyRow,
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } }),
  onCommit?: () => void
): QueryClient {
  if (client.getQueryData(["whoami"]) === undefined) {
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  }
  const card = <ThreadRowCard thread={thread} />;
  const tree: ReactNode = (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        {onCommit === undefined ? (
          card
        ) : (
          <Profiler id="card" onRender={onCommit}>
            {card}
          </Profiler>
        )}
      </QueryClientProvider>
    </MemoryRouter>
  );
  render(tree);
  return client;
}

/** The reading column a thread is drawn in, and where its first unread message is drawn down
 *  it: happy-dom lays nothing out, computes no overflow and scrolls nothing, so what
 *  `whatScrolls` reads to find the box and the rectangles the placement measures are stated
 *  here (`features/doc/readers-place.ts`). */
const COLUMN_TOP = 40;
const COLUMN_HEIGHT = 600;
const UNREAD_BELOW = 500;

function readingColumn(): HTMLElement {
  let scrolled = 0;
  const column = document.createElement("div");
  column.style.overflowY = "auto";
  Object.defineProperty(column, "clientHeight", { configurable: true, get: () => COLUMN_HEIGHT });
  Object.defineProperty(column, "scrollHeight", { configurable: true, get: () => 4_000 });
  Object.defineProperty(column, "scrollTop", {
    configurable: true,
    get: () => scrolled,
    set: (next: number) => {
      scrolled = next;
    },
  });
  document.body.append(column);
  return column;
}

test("a thread opened at its first unread message is the page's own move", async () => {
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  serveCommentThread([
    comment("comment-1", "The retry budget is too small."),
    comment("comment-2", "Agreed.", {
      author: { id: "bob", kind: "user" },
      created_at: "2026-10-12T01:00:00Z",
      reply_to: "comment-1",
    }),
  ]);
  const column = readingColumn();
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (this === column) {
      return {
        bottom: COLUMN_TOP + COLUMN_HEIGHT,
        height: COLUMN_HEIGHT,
        top: COLUMN_TOP,
      } as DOMRect;
    }
    // The first unread message is drawn `UNREAD_BELOW` down the column, and so is each wrapper
    // the thread draws around it - one of which is what the placement measures.
    const holdsUnread = this.querySelector("[data-inbox-thread-first-unread]") !== null;
    const top = COLUMN_TOP + (holdsUnread ? UNREAD_BELOW : 0) - column.scrollTop;
    return { bottom: top + 100, height: 100, top } as DOMRect;
  });
  restores.push(rect);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  // The reads the Inbox already holds when it opens a thread in the reading pane: the body
  // draws its messages in the commit it mounts in, which is the commit whose effect places the
  // reader at the first unread one.
  client.setQueryData(issueQuery("CORE-1").queryKey, {
    closed_at: null,
  } as unknown as IssueDetails);
  client.setQueryData(["comment", "comment-1"], {
    comment: comment("comment-1", "The retry budget is too small."),
    replies: [
      comment("comment-2", "Agreed.", {
        author: { id: "bob", kind: "user" },
        created_at: "2026-10-12T01:00:00Z",
        reply_to: "comment-1",
      }),
    ],
  });

  try {
    render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <ThreadBody openAtFirstUnread thread={commentRow()} />
        </QueryClientProvider>
      </MemoryRouter>,
      { container: column }
    );
    await screen.findByTestId("inbox-thread-comment");

    // The thread opening where the reader left off is the page placing what it draws, written
    // through the one call that records it (`placeInView`, `features/doc/readers-place.ts`): it
    // measures what the browser's own `scrollIntoView({ block: "start" })` would do and then
    // writes it through the recorded call, so a landing correction watching the same column
    // goes on watching (`refocus-when-settled.ts`).
    await waitFor(() => expect(column.scrollTop).toBe(UNREAD_BELOW));
    expect(thePageLeftItThere(column)).toBe(true);

    // The reader scrolls the column themselves, and the correction stops.
    column.scrollTop = 120;
    expect(thePageLeftItThere(column)).toBe(false);
  } finally {
    cleanup();
    column.remove();
  }
});

/** Reads the page with `read` at the end of each commit that draws it, once every layout effect of
 *  that commit has run: what the browser paints for that commit, since it paints no sooner, while
 *  a passive effect can run after that paint. */
function AtCommitEnd({ children, read }: { children: ReactNode; read: () => void }): ReactNode {
  useLayoutEffect(() => read());
  return children;
}

test("a thread opened at its first unread message is scrolled there in the commit that draws it, before the browser paints it", async () => {
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  const read = {
    comment: comment("comment-1", "The retry budget is too small."),
    replies: [
      comment("comment-2", "Agreed.", {
        author: { id: "bob", kind: "user" },
        created_at: "2026-10-12T01:00:00Z",
        reply_to: "comment-1",
      }),
    ],
  };
  spy("getComment", read);
  const column = readingColumn();
  restores.push(
    spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) {
      if (this === column) {
        return {
          bottom: COLUMN_TOP + COLUMN_HEIGHT,
          height: COLUMN_HEIGHT,
          top: COLUMN_TOP,
        } as DOMRect;
      }
      const holdsUnread = this.querySelector("[data-inbox-thread-first-unread]") !== null;
      const top = COLUMN_TOP + (holdsUnread ? UNREAD_BELOW : 0) - column.scrollTop;
      return { bottom: top + 100, height: 100, top } as DOMRect;
    })
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(issueQuery("CORE-1").queryKey, {
    closed_at: null,
  } as unknown as IssueDetails);
  client.setQueryData(["comment", "comment-1"], read);
  /** Where the column stood at the end of each commit that held the first unread message. */
  const painted: number[] = [];
  try {
    render(
      <AtCommitEnd
        read={() => {
          if (column.querySelector("[data-inbox-thread-first-unread]") !== null) {
            painted.push(column.scrollTop);
          }
        }}
      >
        <MemoryRouter>
          <QueryClientProvider client={client}>
            <ThreadBody openAtFirstUnread thread={commentRow()} />
          </QueryClientProvider>
        </MemoryRouter>
      </AtCommitEnd>,
      { container: column }
    );
    await screen.findByTestId("inbox-thread-comment");
    expect(painted[0]).toBe(UNREAD_BELOW);
  } finally {
    cleanup();
    column.remove();
  }
});

// A root long enough to attach in slices, with the thread's first unread reply just under it and
// nothing much below: the placement puts the column as far down as it goes, at its end, which
// leaves the reply in view under the root's last words, in the commit that draws the thread,
// while the root has attached its first slice. Each later slice grows the root above the reply,
// and the place the root's own painter keeps is its words in view, which the slices do not move.
// The column holds the reply where the placement put it at the end of every task, before the
// browser paints it: what Chromium paints out of view, it times as painted out of view.
test("a long root attached in slices keeps the first unread reply below it where the placement put it at the end of every task after the placement", async () => {
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  // 300 paragraphs and their text nodes exceed one attach batch, and stay under the worker's
  // threshold, so the page parses the root itself and attaches it in slices.
  const root = Array.from({ length: 300 }, (_, index) => `${index + 1}`).join("\n\n");
  const read = {
    comment: comment("comment-1", root),
    replies: [
      comment("comment-2", "Agreed.", {
        author: { id: "bob", kind: "user" },
        created_at: "2026-10-12T01:00:00Z",
        reply_to: "comment-1",
      }),
    ],
  };
  spy("getComment", read);
  /** The root's paragraphs attached so far, each 20 px tall, the reply 100 px under them. */
  const paragraphs = () => [
    ...column.querySelectorAll('[data-inbox-thread-turn="comment-1"] .dispatch-markdown p'),
  ];
  const attached = () => paragraphs().length;
  // The column ends at the reply's foot, and a scroll past its end stops there.
  let scrolled = 0;
  const column = document.createElement("div");
  column.style.overflowY = "auto";
  const end = () => 20 * attached() + 100;
  Object.defineProperty(column, "clientHeight", { configurable: true, get: () => COLUMN_HEIGHT });
  Object.defineProperty(column, "scrollHeight", { configurable: true, get: end });
  Object.defineProperty(column, "scrollTop", {
    configurable: true,
    get: () => scrolled,
    set: (next: number) => {
      scrolled = Math.max(0, Math.min(next, end() - COLUMN_HEIGHT));
    },
  });
  document.body.append(column);
  restores.push(
    spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) {
      if (this === column) {
        return {
          bottom: COLUMN_TOP + COLUMN_HEIGHT,
          height: COLUMN_HEIGHT,
          top: COLUMN_TOP,
        } as DOMRect;
      }
      const index = paragraphs().indexOf(this);
      if (index >= 0) {
        const top = COLUMN_TOP + 20 * index - column.scrollTop;
        return { bottom: top + 20, height: 20, top } as DOMRect;
      }
      if (this.matches('[data-inbox-thread-turn="comment-1"] .dispatch-markdown')) {
        const top = COLUMN_TOP - column.scrollTop;
        return { bottom: top + 20 * attached(), height: 20 * attached(), top } as DOMRect;
      }
      const holdsUnread = this.querySelector("[data-inbox-thread-first-unread]") !== null;
      const top = COLUMN_TOP + (holdsUnread ? 20 * attached() : 0) - column.scrollTop;
      return { bottom: top + 100, height: 100, top } as DOMRect;
    })
  );
  const reply = () =>
    column.querySelector("[data-inbox-thread-first-unread]")?.parentElement ?? null;
  const replyAt = () => (reply()?.getBoundingClientRect().top ?? Number.NaN) - COLUMN_TOP;
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(issueQuery("CORE-1").queryKey, {
    closed_at: null,
  } as unknown as IssueDetails);
  client.setQueryData(["comment", "comment-1"], read);
  // A slice ends at its batch of attached nodes, never at the time a slow machine took, so each
  // task attaches one batch.
  restores.push(spyOn(performance, "now").mockReturnValue(0));
  const clock = stepPageTasks();
  try {
    render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <ThreadBody openAtFirstUnread thread={commentRow()} />
        </QueryClientProvider>
      </MemoryRouter>,
      { container: column }
    );
    await act(async () => {});
    const pending = () => column.querySelector("[data-markdown-pending]") !== null;
    expect(pending(), "cannot decide: the root attached in one task").toBe(true);
    expect(attached(), "cannot decide: no words of the root stand above the reply").toBeGreaterThan(
      0
    );
    // The column stops at its end, the reply in view under the root's last words.
    const placedAt = replyAt();
    expect(column.scrollTop).toBe(end() - COLUMN_HEIGHT);
    expect(placedAt).toBeGreaterThan(0);
    expect(placedAt).toBeLessThan(COLUMN_HEIGHT);
    /** Where the reply stood under the column's top at the end of each task since. */
    const tops: number[] = [];
    for (let task = 0; task < 40 && pending(); task += 1) {
      let ran = false;
      clock.stepUntil(() => {
        const stepped = ran;
        ran = true;
        return stepped;
      });
      // The microtasks the task left, as the browser runs them before it paints.
      await act(async () => {});
      tops.push(replyAt());
    }
    expect(pending(), "the root attached whole").toBe(false);
    expect(attached()).toBe(300);
    expect(tops.length).toBeGreaterThan(0);
    expect(tops).toEqual(tops.map(() => placedAt));
  } finally {
    clock.restore();
    cleanup();
    column.remove();
  }
});

/** A stored picture, which the page draws with `loading="lazy"` (`DispatchPicture.tsx`). */
const LAZY_PICTURE = "![shot.png](dispatch://CORE-1/artifact/shot-png@v1)";

/**
 * A thread whose root is `root`, its first unread reply under the root reading `reply`, and, where
 * `later` is given, a second unread reply reading it under the first, opened at the first unread
 * reply in a column with `room` px of room under it, a column's height by default. The root's
 * paragraphs are each 20 px tall, one holding a picture 200 px taller once its picture has loaded
 * (`load`); the reply is 100 px tall under them, a picture in it under its head. `edit` is a live
 * edit that adds a paragraph at the root's end.
 */
async function openWithPicture({
  later,
  loadedAtOpen = false,
  reply = "Agreed.",
  room = COLUMN_HEIGHT,
  root = "![chart](https://example.com/a.png)\n\nThe chart.",
}: {
  later?: string;
  loadedAtOpen?: boolean;
  reply?: string;
  room?: number;
  root?: string;
} = {}) {
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  const bob = { id: "bob", kind: "user" } as const;
  const read = {
    comment: comment("comment-1", root),
    replies: [
      comment("comment-2", reply, {
        author: bob,
        created_at: "2026-10-12T01:00:00Z",
        reply_to: "comment-1",
      }),
      ...(later === undefined
        ? []
        : [
            comment("comment-3", later, {
              author: bob,
              created_at: "2026-10-12T02:00:00Z",
              reply_to: "comment-1",
            }),
          ]),
    ],
  };
  spy("getComment", read);
  let loaded = loadedAtOpen;
  const complete = Object.getOwnPropertyDescriptor(HTMLImageElement.prototype, "complete");
  Object.defineProperty(HTMLImageElement.prototype, "complete", {
    configurable: true,
    get: () => loaded,
  });
  restores.push({
    mockRestore: () => {
      if (complete === undefined) {
        Reflect.deleteProperty(HTMLImageElement.prototype, "complete");
      } else {
        Object.defineProperty(HTMLImageElement.prototype, "complete", complete);
      }
    },
  });
  const rootTurn = '[data-inbox-thread-turn="comment-1"]';
  const paragraphs = () => [...column.querySelectorAll(`${rootTurn} .dispatch-markdown p`)];
  const pictureHeight = () => (loaded ? 200 : 0);
  const heightOf = (paragraph: Element) =>
    20 + (paragraph.querySelector("img") === null ? 0 : pictureHeight());
  const offsetOf = (index: number) =>
    paragraphs()
      .slice(0, index)
      .reduce((sum, paragraph) => sum + heightOf(paragraph), 0);
  const rootHeight = () => offsetOf(paragraphs().length);
  let scrolled = 0;
  const column = document.createElement("div");
  column.style.overflowY = "auto";
  const end = () => rootHeight() + 100 + room;
  Object.defineProperty(column, "clientHeight", { configurable: true, get: () => COLUMN_HEIGHT });
  Object.defineProperty(column, "scrollHeight", { configurable: true, get: end });
  Object.defineProperty(column, "scrollTop", {
    configurable: true,
    get: () => scrolled,
    set: (next: number) => {
      scrolled = Math.max(0, Math.min(next, end() - COLUMN_HEIGHT));
    },
  });
  document.body.append(column);
  restores.push(
    spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) {
      if (this === column) {
        return {
          bottom: COLUMN_TOP + COLUMN_HEIGHT,
          height: COLUMN_HEIGHT,
          top: COLUMN_TOP,
        } as DOMRect;
      }
      const top = COLUMN_TOP - column.scrollTop;
      const index = paragraphs().indexOf(this);
      if (index >= 0) {
        const at = top + offsetOf(index);
        return { bottom: at + heightOf(this), height: heightOf(this), top: at } as DOMRect;
      }
      if (this instanceof HTMLImageElement) {
        const held = paragraphs().findIndex((paragraph) => paragraph.contains(this));
        const at = held >= 0 ? top + offsetOf(held) : top + rootHeight() + 40;
        const height = held >= 0 ? pictureHeight() : 0;
        return { bottom: at + height, height, top: at } as DOMRect;
      }
      if (this.matches(`${rootTurn} .dispatch-markdown`)) {
        return { bottom: top + rootHeight(), height: rootHeight(), top } as DOMRect;
      }
      const holdsUnread = this.querySelector("[data-inbox-thread-first-unread]") !== null;
      const at = top + (holdsUnread ? rootHeight() : 0);
      return { bottom: at + 100, height: 100, top: at } as DOMRect;
    })
  );
  const replyAt = () =>
    (column
      .querySelector("[data-inbox-thread-first-unread]")
      ?.parentElement?.getBoundingClientRect().top ?? Number.NaN) - COLUMN_TOP;
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(issueQuery("CORE-1").queryKey, {
    closed_at: null,
  } as unknown as IssueDetails);
  client.setQueryData(["comment", "comment-1"], read);
  const dispose = () => {
    cleanup();
    column.remove();
  };
  try {
    render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <ThreadBody openAtFirstUnread thread={commentRow()} />
        </QueryClientProvider>
      </MemoryRouter>,
      { container: column }
    );
    await act(async () => {});
  } catch (error) {
    dispose();
    throw error;
  }
  const shown = column.querySelector(`${rootTurn} img`);
  const load = async () => {
    loaded = true;
    await act(async () => {
      shown?.dispatchEvent(new Event("load"));
    });
  };
  const edit = async () => {
    await act(async () => {
      client.setQueryData(["comment", "comment-1"], {
        ...read,
        comment: comment("comment-1", `${root}\n\nAs of today.`),
      });
    });
  };
  return { column, dispose, edit, load, paragraphs, replyAt, shown };
}

// A picture still loading in the root holds the column at the thread's first unread reply: its
// load grows the root above the reply, and the reply stays where the placement put it. Once the
// thread holds nothing still drawing, the column is the reader's. A live edit that grows the root
// later moves the reply down and writes nothing to the column, whose place Chromium's own scroll
// anchoring keeps, as it keeps any reader's place.
test("a thread opened under a picture still loading holds its first unread reply until the picture loads, and a later live edit above the reply moves no column", async () => {
  const { column, dispose, edit, load, paragraphs, replyAt, shown } = await openWithPicture();
  try {
    expect(shown, "cannot decide: the root drew no picture").not.toBeNull();
    // The placement brings the reply to the column's top.
    expect(replyAt()).toBe(0);
    const placed = column.scrollTop;
    await load();
    expect(column.scrollTop, "the load is answered where it is seen").toBe(placed + 200);
    expect(replyAt()).toBe(0);
    await edit();
    expect(paragraphs().length, "the edit drew its new paragraph").toBe(3);
    expect(column.scrollTop).toBe(placed + 200);
    expect(replyAt()).toBe(20);
  } finally {
    dispose();
  }
});

// A thread that holds nothing still drawing once it has opened leaves the column to the reader
// from the start: the first live edit above the reply writes nothing to the column either.
test("a thread opened with nothing still drawing leaves the column to the reader, so a live edit above its first unread reply moves no column", async () => {
  const { column, dispose, edit, paragraphs, replyAt, shown } = await openWithPicture({
    loadedAtOpen: true,
  });
  try {
    expect(shown, "cannot decide: the root drew no picture").not.toBeNull();
    expect(replyAt()).toBe(0);
    const placed = column.scrollTop;
    await edit();
    expect(paragraphs().length, "the edit drew its new paragraph").toBe(3);
    expect(column.scrollTop).toBe(placed);
    expect(replyAt()).toBe(20);
  } finally {
    dispose();
  }
});

// What stands after the turn a thread opened at cannot move it, so a picture in the reply itself,
// a lazy one below the column's foot that the browser never starts and that so stays incomplete,
// holds nothing: with nothing above the reply still drawing, the column is the reader's.
test("a lazy picture under the first unread reply that never loads holds no column, so a live edit above the reply moves no column", async () => {
  const { column, dispose, edit, paragraphs, replyAt } = await openWithPicture({
    reply: `Agreed.\n\n${LAZY_PICTURE}`,
    root: "The shot is in the reply.\n\nIt is below.",
  });
  try {
    const lazy = column.querySelector('[data-inbox-thread-turn="comment-2"] img');
    expect(lazy?.getAttribute("loading"), "cannot decide: the reply drew no lazy picture").toBe(
      "lazy"
    );
    expect(replyAt()).toBe(0);
    const placed = column.scrollTop;
    await edit();
    expect(paragraphs().length, "the edit drew its new paragraph").toBe(3);
    expect(column.scrollTop).toBe(placed);
    expect(replyAt()).toBe(20);
  } finally {
    dispose();
  }
});

// A lazy picture above the reply and above the column's top is one the browser starts only near
// the view, so it may never load; what it grows up there is the browser's own scroll anchoring's
// to keep. It holds nothing.
test("a lazy picture above the first unread reply and out of the column's view holds no column, so a live edit above the reply moves no column", async () => {
  const { column, dispose, edit, paragraphs, replyAt, shown } = await openWithPicture({
    root: `${LAZY_PICTURE}\n\nThe shot.`,
  });
  try {
    expect(shown?.getAttribute("loading"), "cannot decide: the root drew no lazy picture").toBe(
      "lazy"
    );
    expect(replyAt()).toBe(0);
    expect(shown?.getBoundingClientRect().bottom, "out of the column's view").toBeLessThanOrEqual(
      COLUMN_TOP
    );
    const placed = column.scrollTop;
    await edit();
    expect(paragraphs().length, "the edit drew its new paragraph").toBe(3);
    expect(column.scrollTop).toBe(placed);
    expect(replyAt()).toBe(20);
  } finally {
    dispose();
  }
});

// A lazy picture above the reply and in the column's view is one the browser has started, as for
// any picture in view, and its load moves the reply: it holds the column until it has loaded.
test("a lazy picture above the first unread reply and in the column's view holds the reply where it stood until it loads", async () => {
  // Room for 10 px of scroll: the column cannot bring the reply to its top, and the picture's
  // paragraph stands in view above the reply.
  const { dispose, load, replyAt, shown } = await openWithPicture({
    room: 450,
    root: `The shot:\n\n${LAZY_PICTURE}\n\nAs shown.`,
  });
  try {
    expect(shown?.getAttribute("loading"), "cannot decide: the root drew no lazy picture").toBe(
      "lazy"
    );
    expect(shown?.getBoundingClientRect().top, "in the column's view").toBeGreaterThan(COLUMN_TOP);
    const placedAt = replyAt();
    expect(placedAt).toBeGreaterThan(0);
    await load();
    expect(replyAt()).toBe(placedAt);
  } finally {
    dispose();
  }
});

// A later reply whose body is still parsing stands after the turn the thread opened at, so its
// drawing cannot move that turn: with every body before the turn drawn, the column is the reader's.
test("a later reply still parsing under the first unread reply holds no column, so a live edit above the reply moves no column", async () => {
  const worker = installFakeParseWorker();
  try {
    // Longer than `markdownWorkerThreshold`, so the parse worker holds it, here for the whole row.
    const { column, dispose, edit, paragraphs, replyAt } = await openWithPicture({
      later: "A long answer. ".repeat(200),
      root: "The plan.\n\nIt is settled.",
    });
    try {
      await worker.waitForRequests(1);
      expect(
        column.querySelector('[data-inbox-thread-turn="comment-3"] [data-markdown-pending]'),
        "cannot decide: the later reply is not still parsing"
      ).not.toBeNull();
      expect(replyAt()).toBe(0);
      const placed = column.scrollTop;
      await edit();
      expect(paragraphs().length, "the edit drew its new paragraph").toBe(3);
      expect(column.scrollTop).toBe(placed);
      expect(replyAt()).toBe(20);
    } finally {
      dispose();
    }
  } finally {
    restoreParseWorker();
  }
});

test("a thread selected again under a new generation builds Send's words again and keeps the composer's draft, focus and caret", async () => {
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  const client = new QueryClient(NO_RETRY);
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(issueQuery("CORE-1").queryKey, {
    closed_at: null,
  } as unknown as IssueDetails);
  client.setQueryData(["comment", "comment-1"], {
    comment: comment("comment-1", "The retry budget is too small."),
    replies: [],
  });
  const tree = (generation: string) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <InboxOpenGenerationContext value={generation}>
          <InboxOpenPaintScope threadId="comment-1">
            <ThreadBody thread={commentRow({ unread: false })} />
          </InboxOpenPaintScope>
        </InboxOpenGenerationContext>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree("1"));
  const sendWords = () =>
    view.container.querySelector<HTMLElement>(
      `button[type=submit] [${INBOX_OPEN_TEXT_BOX_ATTRIBUTE}]`
    );
  try {
    const field = await screen.findByRole("textbox");
    const send = view.container.querySelector("button[type=submit]");
    const drawn = sendWords();
    expect(drawn?.textContent).toBe("Send");
    expect(drawn?.getAttribute("elementtiming")).toStartWith(inboxOpenPrefix("1", "comment-1"));
    await userEvent.setup().type(field, "Keep this draft");
    (field as HTMLTextAreaElement).setSelectionRange(5, 9);

    view.rerender(tree("2"));

    const again = sendWords();
    expect(again === drawn).toBe(false);
    expect(again?.textContent).toBe("Send");
    expect(again?.getAttribute("elementtiming")).toStartWith(inboxOpenPrefix("2", "comment-1"));
    expect(view.container.querySelector("button[type=submit]") === send).toBe(true);
    expect(screen.getByRole("textbox")).toBe(field);
    expect(field).toHaveValue("Keep this draft");
    expect(field).toHaveFocus();
    expect([
      (field as HTMLTextAreaElement).selectionStart,
      (field as HTMLTextAreaElement).selectionEnd,
    ]).toEqual([5, 9]);
  } finally {
    view.unmount();
  }
});

test("an Agent row's card draws the message, the session's reply and the composer", async () => {
  listed([session]);
  spy("listAgentMessages", [
    {
      message: message("message-1", "Have a look at the build"),
      replies: [
        message("reply-1", "Looked at it.", {
          author: { id: "planner", kind: "session" },
          created_at: "2026-10-12T01:00:00Z",
          in_reply_to: "message-1",
        }),
      ],
    } satisfies MessageRead,
  ]);
  renderCard(plannerAgentRow());

  const body = await screen.findByTestId("inbox-thread-agent");
  // Every message is drawn whole, by the one markdown renderer, which warms asynchronously.
  await waitFor(() => expect(body.textContent).toContain("Have a look at the build"));
  expect(body.textContent).toContain("Looked at it.");
  // The row names the unread reply, so only that message is marked New.
  const turns = [...body.querySelectorAll("[data-inbox-thread-turn]")];
  expect(turns.map((turn) => turn.getAttribute("data-inbox-thread-turn"))).toEqual([
    "message-1",
    "reply-1",
  ]);
  expect(turns[0]?.hasAttribute("data-inbox-thread-unread")).toBe(false);
  expect(turns[1]?.hasAttribute("data-inbox-thread-unread")).toBe(true);
  expect(within(turns[1] as HTMLElement).getByText("New")).toBeTruthy();
  await waitFor(() => expect(body.querySelector("[data-inbox-agent-composer]")).not.toBeNull());
});

test("a selected Agent root outside the list window reads fresh turns after reply marks, withdrawal and rename", async () => {
  const states = spyOn(api, "listAgentStates").mockImplementation(statesOf([session]));
  restores.push(spyOn(api, "listAgents").mockResolvedValue([session]), states);
  const root = message("message-1", "The old question");
  const reply = message("reply-1", "Before reading", {
    author: { id: "planner", kind: "session" },
    in_reply_to: root.id,
  });
  let stage = 0;
  const reads = spyOn(api, "listAgentMessages").mockImplementation(
    async (_session, _press, ...focused: unknown[]) => {
      if (focused[0] !== root.id && stage !== 0) return [];
      return [
        {
          message: root,
          replies: [
            {
              ...reply,
              body:
                ["Before reading", "After reply marks", "After withdrawal", "After rename"][
                  stage
                ] ?? "",
              deliveries:
                stage < 2
                  ? []
                  : [
                      {
                        ...messageDeliveryFields(),
                        accepted_as: "user_turn" as const,
                        accepted_at: "2026-10-12T01:00:05Z",
                        attempt: 1,
                        created_at: "2026-10-12T01:00:01Z",
                        delivery: "steer" as const,
                        envelope_id: "envelope-1",
                        error: null,
                        message_id: reply.id,
                        reply_id: null,
                        session_id: "planner",
                        state: "sent" as const,
                        withdrawn_at: "2026-10-12T01:00:06Z",
                      },
                    ],
            },
          ],
        },
      ];
    }
  );
  restores.push(reads);
  const client = renderCard(plannerAgentRow({ unread_reply_ids: [] }));
  await screen.findByText("Before reading");
  const box = await screen.findByRole("textbox", { name: "Comment" });
  const user = userEvent.setup();
  await user.click(box);
  await user.paste("Keep this draft");
  stage = 1;
  await act(() => client.invalidateQueries({ queryKey: agentMessagesQuery("planner").queryKey }));
  await screen.findByText("After reply marks");
  expect(screen.queryByText("Before reading")).toBeNull();
  expect(box).toHaveValue("Keep this draft");
  expect(box).toHaveFocus();

  stage = 2;
  await act(async () =>
    refreshQueries(
      client,
      eventRefreshTargets(
        {
          actor: { id: "planner", kind: "session" },
          created_at: "2026-10-12T01:00:06Z",
          id: 1,
          issue_key: null,
          notify: false,
          payload: {
            attempt: 1,
            message_id: reply.id,
            session_id: "planner",
            target: "session:planner",
            turn_id: "turn-1",
          },
          seq: 1,
          type: "message.withdrawn",
        } as DispatchEvent,
        "alice"
      )
    )
  );
  await screen.findByText("After withdrawal");
  expect(screen.getByTestId("agent-reply-withdrawn")).toBeInTheDocument();
  expect(box).toHaveValue("Keep this draft");

  stage = 3;
  states.mockImplementation(statesOf([{ ...session, title: "Renamed planner" }]));
  await act(async () => {
    await client.invalidateQueries({ queryKey: ["agent-states"] });
    await client.invalidateQueries({ queryKey: ["agents"] });
  });
  await screen.findByText("After rename");
  expect(turnHeads(screen.getByTestId("inbox-thread-agent"))[1]).toMatch(/^Renamed planner · /);
  expect(box).toHaveValue("Keep this draft");
  expect(box).toHaveFocus();
});

/** The answer one session's reads give while the list holds `message-1`: its conversation, the
 *  same whether the read is the list or the read by that root. */
const listedOnce = (body: string): MessageRead[] => [
  { message: message("message-1", body), replies: [] },
];

/** The newest reply's read-mark watch (`useDwell`): the first element an observer watches other
 *  than the thread body, which watches itself for the order of a refresh's reads. */
function newestReplyWatch(intersections: IntersectionControl): Element {
  const watched = intersections
    .observed()
    .find((element) => !element.hasAttribute("data-inbox-thread-body"));
  if (watched === undefined) throw new Error("The newest reply is not watched");
  return watched;
}

const agentWithdrawalTargets = () =>
  eventRefreshTargets(
    {
      actor: { id: "planner", kind: "session" },
      created_at: "2026-10-12T01:00:06Z",
      id: 1,
      issue_key: null,
      notify: false,
      payload: {
        attempt: 1,
        message_id: "reply-1",
        session_id: "planner",
        target: "session:planner",
        turn_id: "turn-1",
      },
      seq: 1,
      type: "message.withdrawn",
    } as DispatchEvent,
    "alice"
  );

for (const outcome of ["paint", "refusal"] as const) {
  test(`an Agent conversation kept drawn during eviction keeps its open's paint watcher until ${outcome}`, async () => {
    listed([session]);
    const focused = Promise.withResolvers<AgentConversationRead[]>();
    spy("listAgentMessages", []).mockImplementation(async (_session, _press, root) =>
      root === undefined ? [] : focused.promise
    );
    const initial: AgentConversationRead[] = [
      { message: message("message-1", "Still drawn"), replies: [], unread: false },
    ];
    const main = document.createElement("main");
    main.id = "main-content";
    const paint = mockFirstScreen(main);
    const release = holdFirstScreenWithoutContent("inbox");
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    const queryKey = agentMessagesQuery("planner").queryKey;
    client.setQueryData(queryKey, initial);
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
    let unmount: (() => void) | undefined;
    try {
      paint.observe("/", observeBrowserTimings);
      startBrowserVisit("/", "/", "inbox", undefined);
      paint.now.mockReturnValue(100);
      const press = beginNamedPress("dispatch.inbox.open", {
        isTrusted: true,
        target: main,
        timeStamp: 100,
        type: "click",
      });
      if (press?.name !== "dispatch.inbox.open") throw new Error("The open was not timed");
      const requestId = "9d33c3e5-8b1e-470f-8043-1fa5f1babc57";
      press.attempted = true;
      press.attempts = 1;
      press.answeredRequestStart = 110;
      press.request = {
        attempts: 1,
        fields: {
          request_id: requestId,
          request_ms: 10,
          request_route: DISPATCH_TIMING_GET_ROUTES.live,
        },
      };
      const open: InboxOpenTiming = {
        canTimeRead: () => false,
        isCurrent: () => true,
        press,
        ready: 0,
        result: initial,
      };
      paint.now.mockReturnValue(120);
      ({ unmount } = render(
        <MemoryRouter>
          <QueryClientProvider client={client}>
            <InboxOpenContext.Provider value={open}>
              <section id="inbox-pane">
                <InboxOpenPaintScope threadId="message-1">
                  <ThreadBody thread={plannerAgentRow({ unread_reply_ids: [] })} />
                </InboxOpenPaintScope>
              </section>
            </InboxOpenContext.Provider>
          </QueryClientProvider>
        </MemoryRouter>,
        { container: main }
      ));
      const target = () =>
        main.querySelector<HTMLElement>('[data-inbox-thread-turn="message-1"] [elementtiming]');
      // The composer comes once the registry answers for the session, so its answer lands inside
      // this wait rather than in the middle of the eviction below.
      await onRealTurns(
        () => target() !== null && main.querySelector("[data-inbox-agent-composer]") !== null,
        "the selected conversation's paint target and its composer",
        { each: () => act(() => jest.advanceTimersByTime(1)) }
      );
      const content = target();
      if (content === null) throw new Error("The selected conversation has no paint target");
      content.getBoundingClientRect = () => new DOMRect(0, 0, 200, 40);
      const body = content.closest<HTMLElement>("[data-inbox-open-body]");
      if (body === null) throw new Error("The selected conversation has no paint body");
      body.getBoundingClientRect = () => new DOMRect(0, 0, 200, 40);
      expect(open.ready).toBe(1);
      expect(paint.mark).not.toHaveBeenCalled();
      await act(() => client.invalidateQueries({ queryKey }));
      await onRealTurns(
        () => client.getQueryState([...queryKey, "root", "message-1"])?.fetchStatus === "fetching",
        "the read by root to be out",
        { each: () => act(() => jest.advanceTimersByTime(1)) }
      );
      expect(screen.getByText("Still drawn")).toBeInTheDocument();
      expect(target()).toBe(content);
      expect(open.ready).toBe(1);
      if (outcome === "refusal") {
        await act(async () =>
          focused.reject(new ApiError(403, { code: "THREAD_FORBIDDEN", error: "Access refused" }))
        );
        await onRealTurns(() => open.ready === 0, "the refused open to stop waiting for paint", {
          each: () => act(() => jest.advanceTimersByTime(1)),
        });
        expect(screen.getByText("Could not load this conversation.")).toBeInTheDocument();
      }
      paint.now.mockReturnValue(170);
      paint.emit([elementPaint(content, 160)]);
      if (outcome === "refusal") {
        expect(paint.mark).not.toHaveBeenCalled();
      } else {
        expect(paint.mark).toHaveBeenCalledWith(
          "dispatch.inbox.open",
          expect.objectContaining({
            duration_ms: 60,
            render_source: "element",
            request_id: requestId,
            request_ms: 10,
            request_route: DISPATCH_TIMING_GET_ROUTES.live,
            request_start_ms: 10,
          })
        );
      }
    } finally {
      unmount?.();
      client.clear();
      release();
      identifyBrowserUser(undefined);
      paint.restore();
    }
  });
}

/** The session whose reply each thread below holds: the registry lists it as `Planner`
 *  (`session`), and its write carries no title of its own, so a byline drawn before the registry
 *  answers reads `session:planner…`. */
const REPLYING_SESSION = { id: "planner", kind: "session" } as const;
const sessionAsk = answeredAsk({ issue_key: "CORE-1" });

/** A thread of each kind the Inbox draws whole, with the session's reply in it, as the client
 *  holds it at the press: its own read has answered. */
const sessionThreads = [
  {
    kind: "comment",
    row: commentRow({ unread: false }),
    seed: (client: QueryClient) =>
      client.setQueryData(["comment", "comment-1"], {
        comment: comment("comment-1", "The retry budget is too small."),
        replies: [
          comment("comment-2", "Raised it.", {
            author: REPLYING_SESSION,
            created_at: "2026-10-12T01:00:00Z",
            reply_to: "comment-1",
          }),
        ],
      }),
    threadId: "comment-1",
    turn: '[data-inbox-thread-turn="comment-2"]',
  },
  {
    kind: "issue message",
    row: commentRow({ kind: "message", thread_id: "message-1", unread: false }),
    seed: (client: QueryClient) =>
      client.setQueryData(["issue-message", "CORE-1", "message-1"], {
        message: message("message-1", "Have a look at the build", {
          issue_key: "CORE-1",
          target: null,
        }),
        replies: [
          message("reply-1", "Looked at it.", {
            author: REPLYING_SESSION,
            created_at: "2026-10-12T01:00:00Z",
            in_reply_to: "message-1",
            issue_key: "CORE-1",
            target: null,
          }),
        ],
      } satisfies MessageRead),
    threadId: "message-1",
    turn: '[data-inbox-thread-turn="reply-1"]',
  },
  {
    kind: "ask",
    row: commentRow({
      kind: "ask",
      ref: `/issues/CORE-1?ask=${sessionAsk.id}`,
      thread_id: sessionAsk.id,
      unread: false,
    }),
    seed: (client: QueryClient) =>
      client.setQueryData(["ask-thread", sessionAsk.id], {
        ...askRead(sessionAsk),
        replies: [
          comment("reply-1", "Shipping it tonight.", {
            ask_id: sessionAsk.id,
            author: REPLYING_SESSION,
            created_at: "2026-10-12T01:00:00Z",
          }),
        ],
      }),
    threadId: sessionAsk.id,
    turn: "[data-reply]",
  },
  {
    kind: "Agent",
    row: plannerAgentRow({ unread_reply_ids: [] }),
    seed: (client: QueryClient) =>
      client.setQueryData(agentMessagesQuery("planner").queryKey, [
        {
          message: message("message-1", "Have a look at the build"),
          replies: [
            message("reply-1", "Looked at it.", {
              author: REPLYING_SESSION,
              created_at: "2026-10-12T01:00:00Z",
              in_reply_to: "message-1",
            }),
          ],
        } satisfies MessageRead,
      ]),
    threadId: "message-1",
    turn: '[data-inbox-thread-turn="reply-1"]',
  },
] as const;

/** A thread an open row draws: its row, its own read as the client holds it at the press
 *  (`seed`), and the turn whose byline the row watches. */
interface ThreadCase {
  readonly kind: string;
  readonly row: MyReplyRow;
  readonly seed: (client: QueryClient) => void;
  readonly threadId: string;
  readonly turn: string;
}

/** A timed Inbox open of `thread` in the reading pane's place, under a stand-in for Chromium's paint
 *  observer, with the thread's own read answered before the press (`seed`). */
function openThread(thread: ThreadCase, client: QueryClient) {
  const main = document.createElement("main");
  main.id = "main-content";
  const paint = mockFirstScreen(main);
  const release = holdFirstScreenWithoutContent("inbox");
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(issueQuery("CORE-1").queryKey, {
    closed_at: null,
  } as unknown as IssueDetails);
  thread.seed(client);
  paint.observe("/", observeBrowserTimings);
  startBrowserVisit("/", "/", "inbox", undefined);
  paint.now.mockReturnValue(100);
  const press = beginNamedPress("dispatch.inbox.open", {
    isTrusted: true,
    target: main,
    timeStamp: 100,
    type: "click",
  });
  if (press?.name !== "dispatch.inbox.open") throw new Error("The open was not timed");
  const open: InboxOpenTiming = {
    canTimeRead: () => false,
    isCurrent: () => true,
    press,
    ready: 0,
  };
  const turn = () => main.querySelector<HTMLElement>(thread.turn);
  const byline = () => turn()?.querySelector<HTMLElement>("[data-agent-name]") ?? null;
  // The result is drawn under no Inbox list, so in the first selection generation.
  const prefix = inboxOpenPrefix("0", thread.threadId);
  const targets = () => [...main.querySelectorAll<HTMLElement>(`[elementtiming^="${prefix}"]`)];
  const placeBylines = (top: number) => {
    for (const drawn of main.querySelectorAll<HTMLElement>("[data-agent-name]")) {
      drawn.getBoundingClientRect = () => new DOMRect(0, top, 200, 16);
    }
  };
  paint.now.mockReturnValue(120);
  const { unmount } = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <InboxOpenContext.Provider value={open}>
          <section id="inbox-pane">
            <InboxOpenPaintScope threadId={thread.threadId}>
              <ThreadBody thread={thread.row} />
            </InboxOpenPaintScope>
          </section>
        </InboxOpenContext.Provider>
      </QueryClientProvider>
    </MemoryRouter>,
    { container: main }
  );
  const advance = () => act(() => jest.advanceTimersByTime(1));
  const naming = () => main.querySelector(`[${INBOX_OPEN_NAMING_ATTRIBUTE}]`);
  return {
    advance,
    byline,
    /** Lays every byline now drawn out in view. */
    bylinesInView: () => placeBylines(0),
    /** Lays every byline now drawn out below the window. */
    bylinesBelowView: () => placeBylines(window.innerHeight + 400),
    /** The box the watched byline draws its name in, inside its link. */
    nameBox: () => byline()?.querySelector<HTMLElement>(`[${INBOX_OPEN_TEXT_BOX_ATTRIBUTE}]`),
    naming,
    paint,
    /** Delivers a paint at `at` of every timed target now drawn, each in view. */
    paintTargets(at: number) {
      const drawn = targets();
      for (const target of drawn) {
        target.getBoundingClientRect = () => new DOMRect(0, 0, 200, 40);
        const body = target.closest<HTMLElement>("[data-inbox-open-body]");
        if (body !== null) body.getBoundingClientRect = () => new DOMRect(0, 0, 200, 40);
      }
      paint.now.mockReturnValue(at + 10);
      paint.emit(drawn.map((target) => elementPaint(target, at)));
    },
    /** The text blocks of the thread's bodies, which no byline draws again. */
    paragraphs: () => [...main.querySelectorAll(".dispatch-markdown p")],
    prefix,
    targets,
    turn,
    /** Waits for the thread's bodies to draw, gives what the watched byline and the bodies hold
     *  then, settles the registry's read with `settle` and waits for the names to settle. */
    async settleNames(settle: () => void) {
      await onRealTurns(() => targets().length > 0, "the thread's paint targets", {
        each: advance,
      });
      const before = {
        link: byline()?.querySelector("a") ?? null,
        nameBox: byline()?.querySelector(`[${INBOX_OPEN_TEXT_BOX_ATTRIBUTE}]`) ?? null,
        paragraphs: [...main.querySelectorAll(".dispatch-markdown p")],
      };
      await act(async () => settle());
      await onRealTurns(() => naming() === null, "the names settled", { each: advance });
      await act(async () => {});
      return before;
    },
    restore() {
      unmount();
      client.clear();
      release();
      identifyBrowserUser(undefined);
      paint.restore();
    },
  };
}

/** Each place of `after` that does not hold the very element `before` held there, with what it
 *  holds now. A body drawn again holds new elements of the same structure, which `toEqual` takes
 *  for the same, so only identity tells a body kept from a body drawn again. */
function drawnAgain(after: readonly Element[], before: readonly Element[]): string[] {
  if (before.length === 0) throw new Error("cannot decide: no body was drawn before");
  return Array.from({ length: Math.max(after.length, before.length) }, (_, place) => place)
    .filter((place) => after[place] !== before[place])
    .map((place) => `${place}: ${after[place]?.textContent ?? "nothing"}`);
}

/** The registry's states read, answered as a listener listing `listed` answers it once `states`
 *  settles. */
function heldStates(listed: Agent[]) {
  const states = Promise.withResolvers<void>();
  const read = spyOn(api, "listAgentStates").mockImplementation(async (sessions, roles) => {
    await states.promise;
    return statesOf(listed)(sessions, roles);
  });
  restores.push(spyOn(api, "listAgents").mockResolvedValue(listed), read);
  return { read, states };
}

const NO_RETRY = { defaultOptions: { queries: { retry: false, staleTime: Infinity } } };

// A byline the registry names once the bodies have drawn draws its new name in a box of its own,
// built tagged for the open, inside the link it keeps: that box times the paint of what the reader
// sees now, and no body is drawn again for it.
for (const thread of sessionThreads) {
  test(`an Inbox open of a ${thread.kind} thread draws at once, and once the registry titles the session its byline drew by a fallback name, builds the name's box again inside the same link and draws no body again`, async () => {
    const { states } = heldStates([session]);
    if (thread.kind === "ask") spy("getIssueSubscribers", []);
    const opened = openThread(thread, new QueryClient(NO_RETRY));
    try {
      expect(opened.turn()?.textContent).toContain("session:planner…");
      expect(opened.byline()?.hasAttribute(INBOX_OPEN_NAMING_ATTRIBUTE)).toBe(true);
      const before = await opened.settleNames(() => states.resolve());
      expect(before.nameBox?.textContent).toBe("session:planner…");
      const named = opened.nameBox();
      expect(named?.textContent).toBe("Planner");
      expect(named === before.nameBox).toBe(false);
      expect(named?.getAttribute("elementtiming")).toStartWith(opened.prefix);
      expect(opened.byline()?.querySelector("a") === before.link).toBe(true);
      expect(drawnAgain(opened.paragraphs(), before.paragraphs)).toEqual([]);
    } finally {
      opened.restore();
    }
  });
}

const commentThread = sessionThreads[0];

// The registry answers that it does not list the session, as it answers for an ended one: the
// byline keeps its fallback name, but its state mark turns from the dashed "Running state unknown"
// into the solid "Not running", which the reader sees as much as a name, so its box is built again.
test("an Inbox open whose byline keeps its name but turns from an unknown state to not running builds the name's box again", async () => {
  const { states } = heldStates([]);
  const opened = openThread(commentThread, new QueryClient(NO_RETRY));
  try {
    expect(opened.byline()?.getAttribute("data-agent-state")).toBe("unknown");
    const before = await opened.settleNames(() => states.resolve());
    expect(opened.byline()?.getAttribute("data-agent-state")).toBe("not-running");
    expect(opened.nameBox()?.textContent).toBe("session:planner…");
    expect(opened.nameBox() === before.nameBox).toBe(false);
    expect(drawnAgain(opened.paragraphs(), before.paragraphs)).toEqual([]);
  } finally {
    opened.restore();
  }
});

/** `commentThread` with its session's reply carrying the title its write was stamped with. */
const stampedThread: ThreadCase = {
  ...commentThread,
  seed: (client) =>
    client.setQueryData(["comment", "comment-1"], {
      comment: comment("comment-1", "The retry budget is too small."),
      replies: [
        comment("comment-2", "Raised it.", {
          author: { ...REPLYING_SESSION, origin: { session_title: "Planner" } },
          created_at: "2026-10-12T01:00:00Z",
          reply_to: "comment-1",
        }),
      ],
    }),
};

// A refilling listener answers 503 with a Retry-After of 5 s, which the page's own retries wait
// out. The byline drew the title its write carries and an unknown state, and a failed read leaves
// both as drawn: it stops marking itself at the first failed attempt, waiting for no retry, and
// keeps the box it drew.
test("a byline whose registry read fails once stops marking itself at that attempt and keeps the box its write's title drew", async () => {
  const { read, states } = heldStates([session]);
  const client = appQueryClient();
  const opened = openThread(stampedThread, client);
  try {
    await onRealTurns(() => opened.targets().length > 0, "the thread's paint targets", {
      each: opened.advance,
    });
    const drawn = opened.nameBox();
    expect(drawn?.textContent).toBe("Planner");
    expect(opened.naming()).not.toBeNull();
    await act(async () =>
      states.reject(
        new ApiError(503, { code: "ENVOY_REFILLING", error: "The agent list is refilling" }, 5_000)
      )
    );
    await onRealTurns(
      () =>
        client
          .getQueryCache()
          .findAll({ queryKey: ["agent-states"] })
          .some((query) => query.state.fetchFailureCount > 0),
      "the registry read's first failed attempt",
      { each: opened.advance }
    );
    await act(async () => {});
    expect(opened.naming()).toBeNull();
    expect(opened.nameBox() === drawn).toBe(true);
    expect(opened.byline()?.getAttribute("data-agent-state")).toBe("unknown");
    expect(read).toHaveBeenCalledTimes(1);
  } finally {
    opened.restore();
  }
});

// The registry titles the session as its write did, so the byline's name stays as drawn; only its
// state mark changes, the dashed "Running state unknown" turning into the filled "Running". The
// box is keyed by the state too, so it is built again for the state mark alone.
test("a byline whose registry repeats the title its write carries builds the name's box again for its state mark alone", async () => {
  const { states } = heldStates([session]);
  const opened = openThread(stampedThread, new QueryClient(NO_RETRY));
  try {
    expect(opened.byline()?.getAttribute("data-agent-state")).toBe("unknown");
    const before = await opened.settleNames(() => states.resolve());
    expect(before.nameBox?.textContent).toBe("Planner");
    expect(opened.nameBox()?.textContent).toBe("Planner");
    expect(opened.nameBox() === before.nameBox).toBe(false);
    expect(opened.byline()?.getAttribute("data-agent-state")).toBe("running");
  } finally {
    opened.restore();
  }
});

// A byline below the fold draws nothing the reader sees yet: the open waits for none of it, and
// completes at the paint of what is in view. A byline marks itself while its registry entry has
// not settled whether or not an open still waits: after the open's mark, one whose session
// settles reads no layout and draws no body again, and one drawn later marks itself until its own
// session settles.
test("a byline whose session settles after the open's mark reads no layout and draws no body again, and a later one marks itself as before the mark", async () => {
  const states = Promise.withResolvers<void>();
  const read = spyOn(api, "listAgentStates")
    .mockImplementationOnce(async (sessions, roles) => {
      await states.promise;
      return statesOf([session])(sessions, roles);
    })
    .mockImplementation(() => new Promise(() => {}));
  restores.push(spyOn(api, "listAgents").mockResolvedValue([session]), read);
  const client = new QueryClient(NO_RETRY);
  const opened = openThread(commentThread, client);
  try {
    await onRealTurns(() => opened.targets().length > 0, "the thread's paint targets", {
      each: opened.advance,
    });
    opened.bylinesBelowView();
    opened.paintTargets(160);
    expect(opened.paint.mark).toHaveBeenCalledWith(
      "dispatch.inbox.open",
      expect.objectContaining({ duration_ms: 60, render_source: "element" })
    );
    expect(opened.naming()).not.toBeNull();
    const paragraphs = opened.paragraphs();
    const byline = opened.byline();
    if (byline === null) throw new Error("the reply drew no byline");
    const layout = jest.fn(() => new DOMRect(0, 0, 200, 16));
    byline.getBoundingClientRect = layout;
    await act(async () => states.resolve());
    await onRealTurns(
      () => opened.turn()?.textContent?.includes("Planner") === true,
      "the byline titled",
      { each: opened.advance }
    );
    await act(async () => {});
    expect(layout).not.toHaveBeenCalled();
    expect(opened.naming()).toBeNull();
    expect(drawnAgain(opened.paragraphs(), paragraphs)).toEqual([]);
    await act(async () => {
      client.setQueryData<CommentRead>(["comment", "comment-1"], (thread) =>
        thread === undefined
          ? thread
          : {
              ...thread,
              replies: [
                ...(thread.replies ?? []),
                comment("comment-3", "Reviewed it.", {
                  author: { id: "reviewer", kind: "session" },
                  created_at: "2026-10-12T02:00:00Z",
                  reply_to: "comment-1",
                }),
              ],
            }
      );
    });
    await onRealTurns(
      () => document.querySelector('[data-inbox-thread-turn="comment-3"]') !== null,
      "the reply that landed after the mark",
      { each: opened.advance }
    );
    const later = document.querySelector('[data-inbox-thread-turn="comment-3"] [data-agent-name]');
    expect(later?.getAttribute("data-agent-state")).toBe("unknown");
    expect(later?.hasAttribute(INBOX_OPEN_NAMING_ATTRIBUTE)).toBe(true);
  } finally {
    opened.restore();
  }
});

// A first failed attempt settles the byline. A reply by another session then lands, which puts a
// new chunk of names in the page's set: its read starts with no failed attempt, and the byline
// settled on the old chunk stays settled, so the page waits for that session's name no longer.
test("a byline settled on a failed attempt stays settled when its session's chunk is read again", async () => {
  const read = spyOn(api, "listAgentStates")
    .mockImplementationOnce(async () => {
      throw new ApiError(
        503,
        { code: "ENVOY_REFILLING", error: "The agent list is refilling" },
        5_000
      );
    })
    .mockImplementation(() => new Promise(() => {}));
  restores.push(spyOn(api, "listAgents").mockResolvedValue([session]), read);
  const client = appQueryClient();
  const opened = openThread(commentThread, client);
  const naming = (turn: string) =>
    document
      .querySelector(`[data-inbox-thread-turn="${turn}"] [data-agent-name]`)
      ?.hasAttribute(INBOX_OPEN_NAMING_ATTRIBUTE);
  try {
    await onRealTurns(
      () =>
        client
          .getQueryCache()
          .findAll({ queryKey: ["agent-states"] })
          .some((query) => query.state.fetchFailureCount > 0),
      "the registry read's first failed attempt",
      { each: opened.advance }
    );
    await act(async () => {});
    expect(naming("comment-2")).toBe(false);
    await act(async () => {
      client.setQueryData<CommentRead>(["comment", "comment-1"], (thread) =>
        thread === undefined
          ? thread
          : {
              ...thread,
              replies: [
                ...(thread.replies ?? []),
                comment("comment-3", "Reviewed it.", {
                  author: { id: "reviewer", kind: "session" },
                  created_at: "2026-10-12T02:00:00Z",
                  reply_to: "comment-1",
                }),
              ],
            }
      );
    });
    await onRealTurns(() => read.mock.calls.length === 2, "the new chunk's read", {
      each: opened.advance,
    });
    await act(async () => {});
    expect(naming("comment-3")).toBe(true);
    expect(naming("comment-2")).toBe(false);
  } finally {
    opened.restore();
  }
});

/** A second session: one that wrote a thread's root, or whose reply lands once it has drawn. */
const reviewer: Agent = { ...session, session_id: "reviewer", title: "Reviewer" };

/** `commentThread` with its root written by `reviewer`, so two sessions' bylines are drawn. */
const twoSessionThread: ThreadCase = {
  ...commentThread,
  seed: (client) =>
    client.setQueryData(["comment", "comment-1"], {
      comment: comment("comment-1", "The retry budget is too small.", {
        author: { id: "reviewer", kind: "session" },
      }),
      replies: [
        comment("comment-2", "Raised it.", {
          author: REPLYING_SESSION,
          created_at: "2026-10-12T01:00:00Z",
          reply_to: "comment-1",
        }),
      ],
    }),
};

// Two bylines that one answer settles each build their own name's box again, and no body is drawn
// again for either.
test("two bylines one answer settles each build their name's box again, and no body is drawn again", async () => {
  const { states } = heldStates([session, reviewer]);
  const opened = openThread(twoSessionThread, new QueryClient(NO_RETRY));
  const boxes = () =>
    ["comment-1", "comment-2"].map((turn) =>
      document.querySelector(
        `[data-inbox-thread-turn="${turn}"] [data-agent-name] [${INBOX_OPEN_TEXT_BOX_ATTRIBUTE}]`
      )
    );
  try {
    await onRealTurns(() => opened.targets().length > 0, "the thread's paint targets", {
      each: opened.advance,
    });
    for (const turn of ["comment-1", "comment-2"]) {
      const byline = document.querySelector(`[data-inbox-thread-turn="${turn}"] [data-agent-name]`);
      expect(byline?.hasAttribute(INBOX_OPEN_NAMING_ATTRIBUTE)).toBe(true);
    }
    const drawn = boxes();
    const before = await opened.settleNames(() => states.resolve());
    const named = boxes();
    expect(named.map((box) => box?.textContent)).toEqual(["Reviewer", "Planner"]);
    expect(named.some((box, index) => box === drawn[index])).toBe(false);
    expect(drawnAgain(opened.paragraphs(), before.paragraphs)).toEqual([]);
  } finally {
    opened.restore();
  }
});

const agentThread = sessionThreads[3];

// The Agent thread's composer is drawn only once the registry has answered for the session: until
// then the thread itself, drawn anyway, says the composer is still to come, with no placeholder of
// its own; the composer then comes with Send's words in a box built tagged.
test("an Agent thread marks the composer's wait on the thread itself until the registry answers for the session, and the composer then comes with Send's words in a tagged box", async () => {
  const { states } = heldStates([session]);
  const opened = openThread(agentThread, new QueryClient(NO_RETRY));
  const thread = () => document.querySelector<HTMLElement>('[data-inbox-thread="message-1"]');
  try {
    await onRealTurns(() => opened.targets().length > 0, "the thread's paint targets", {
      each: opened.advance,
    });
    expect(document.querySelector("[data-inbox-agent-composer]")).toBeNull();
    expect(thread()?.hasAttribute(INBOX_OPEN_NAMING_ATTRIBUTE)).toBe(true);
    const drawn = thread();
    await act(async () => states.resolve());
    await onRealTurns(
      () =>
        opened.naming() === null && document.querySelector("[data-inbox-agent-composer]") !== null,
      "the composer drawn",
      { each: opened.advance }
    );
    expect(thread() === drawn).toBe(true);
    const send = document.querySelector<HTMLElement>(
      `[data-inbox-agent-composer] button[type=submit] [${INBOX_OPEN_TEXT_BOX_ATTRIBUTE}]`
    );
    expect(send?.textContent).toBe("Send");
    expect(send?.getAttribute("elementtiming")).toStartWith(opened.prefix);
  } finally {
    opened.restore();
  }
});

/** The Agent thread with its root alone, so no session's byline is drawn to settle. */
const rootOnlyAgentThread: ThreadCase = {
  ...agentThread,
  seed: (client) =>
    client.setQueryData(agentMessagesQuery("planner").queryKey, [
      {
        message: message("message-1", "Have a look at the build"),
        replies: [],
      } satisfies MessageRead,
    ]),
  turn: '[data-inbox-thread-turn="message-1"]',
};

/** The Agent thread with two follow-ups of the reader's under its root, so no session's byline is
 *  drawn to settle. */
const followedAgentThread: ThreadCase = {
  ...rootOnlyAgentThread,
  seed: (client) =>
    client.setQueryData(agentMessagesQuery("planner").queryKey, [
      {
        message: message("message-1", "Have a look at the build"),
        replies: [
          message("reply-1", "And at the deploy", {
            created_at: "2026-10-12T01:00:00Z",
            in_reply_to: "message-1",
          }),
          message("reply-2", "And at its logs", {
            created_at: "2026-10-12T02:00:00Z",
            in_reply_to: "message-1",
          }),
        ],
      } satisfies MessageRead,
    ]),
};

/** Opens `thread` while the registry's read is held and paints its turns at 160; the registry then
 *  answers without the session, `drawn` reads the page once the line saying so is drawn, the line
 *  paints at 260, and the open must end at that paint. */
async function endsAtTheEndedLine(thread: ThreadCase, drawn: () => void): Promise<void> {
  const answer = Promise.withResolvers<void>();
  const real = Element.prototype.getBoundingClientRect;
  restores.push(
    spyOn(api, "listAgents").mockImplementation(async () => {
      await answer.promise;
      return [];
    }),
    spyOn(api, "listAgentStates").mockImplementation(async (sessions, roles) => {
      await answer.promise;
      return statesOf([])(sessions, roles);
    }),
    // The thread and the line stand in view from their draw, as the turns do once laid out below.
    spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) {
      return this.matches('[data-inbox-thread], [data-testid="agent-session-ended"]')
        ? new DOMRect(0, 0, 200, 80)
        : real.call(this);
    })
  );
  const opened = openThread(thread, new QueryClient(NO_RETRY));
  const ended = () => document.querySelector<HTMLElement>('[data-testid="agent-session-ended"]');
  try {
    await onRealTurns(() => opened.targets().length > 0, "the thread's paint targets", {
      each: opened.advance,
    });
    const turns = opened.targets();
    opened.paintTargets(160);
    expect(opened.paint.mark).not.toHaveBeenCalled();
    await act(async () => answer.resolve());
    await onRealTurns(() => opened.naming() === null && ended() !== null, "the line drawn", {
      each: opened.advance,
    });
    expect(opened.paint.mark).not.toHaveBeenCalled();
    drawn();
    const line = opened.targets().filter((target) => !turns.includes(target));
    opened.paint.now.mockReturnValue(270);
    opened.paint.emit([
      ...turns.map((target) => elementPaint(target, 160)),
      ...line.map((target) => elementPaint(target, 260)),
    ]);
    expect(opened.paint.mark).toHaveBeenCalledWith(
      "dispatch.inbox.open",
      expect.objectContaining({ duration_ms: 160, render_source: "element" })
    );
  } finally {
    opened.restore();
  }
}

// Where the registry answers without the thread's session, its answer draws the line saying the
// session is not listed, and nothing else: the open waited for that answer, so it ends at the
// line's paint.
test("an Agent thread whose registry answers without its session ends its open at the paint of the line saying so", async () => {
  await endsAtTheEndedLine(rootOnlyAgentThread, () => {});
});

// The line is no reply box: under Newest first, which puts the reply box under the root, it still
// follows the whole thread, as it does outside an Inbox result.
test("under Newest first an Agent thread's line saying its session is not listed follows its last reply, and the open ends at the line's paint", async () => {
  window.localStorage.setItem(userPreferenceStorageKey("alice", "inbox.thread-order"), "newest");
  await endsAtTheEndedLine(followedAgentThread, () => {
    const drawnInOrder = [
      ...document.querySelectorAll('[data-inbox-thread-turn], [data-testid="agent-session-ended"]'),
    ].map((drawn) => drawn.getAttribute("data-inbox-thread-turn") ?? "the line");
    expect(drawnInOrder).toEqual(["message-1", "reply-2", "reply-1", "the line"]);
  });
});

/** A read comment thread whose oldest reply, by the session, folds behind **Show 1 earlier
 *  reply**, under two newer replies by people. */
const foldedThread: ThreadCase = {
  ...commentThread,
  seed: (client) =>
    client.setQueryData(["comment", "comment-1"], {
      comment: comment("comment-1", "The retry budget is too small."),
      replies: [
        comment("comment-2", "Raised it.", {
          author: REPLYING_SESSION,
          created_at: "2026-10-12T01:00:00Z",
          reply_to: "comment-1",
        }),
        comment("comment-3", "Agreed.", {
          author: { id: "bob", kind: "user" },
          created_at: "2026-10-12T02:00:00Z",
          reply_to: "comment-1",
        }),
        comment("comment-4", "Thanks.", {
          created_at: "2026-10-12T03:00:00Z",
          reply_to: "comment-1",
        }),
      ],
    }),
  turn: '[data-inbox-thread-turn="comment-4"]',
};

// A folded reply is not drawn, so its session names no byline the open could wait for, and its
// title, once the registry gives it, changes nothing on screen to draw again for.
test("an Inbox open whose only session wrote a folded reply waits for none, and draws nothing again once the registry titles it", async () => {
  const { states } = heldStates([session]);
  const opened = openThread(foldedThread, new QueryClient(NO_RETRY));
  try {
    await onRealTurns(() => opened.targets().length > 0, "the thread's paint targets", {
      each: opened.advance,
    });
    expect(opened.turn()).not.toBeNull();
    expect(document.querySelector('[data-inbox-thread-turn="comment-2"]')).toBeNull();
    expect(opened.naming()).toBeNull();
    const earlier = opened.targets();
    opened.bylinesInView();
    opened.paintTargets(160);
    expect(opened.paint.mark).toHaveBeenCalledWith(
      "dispatch.inbox.open",
      expect.objectContaining({ duration_ms: 60, render_source: "element" })
    );
    await act(async () => states.resolve());
    await act(async () => {});
    expect(drawnAgain(opened.targets(), earlier)).toEqual([]);
  } finally {
    opened.restore();
  }
});

// A reply that lands by a session the registry has not answered for draws a byline that marks
// itself until that session settles, and then builds its name's box again.
test("a reply that lands after the thread drew marks its byline until the registry names its session, then builds the name's box again", async () => {
  const { states } = heldStates([session, reviewer]);
  const client = new QueryClient(NO_RETRY);
  client.setQueryData(agentStatesQuery(["session:planner"]).queryKey, [stateRow(session)]);
  const opened = openThread(
    { ...commentThread, turn: '[data-inbox-thread-turn="comment-3"]' },
    client
  );
  try {
    await onRealTurns(
      () => document.querySelector('[data-inbox-thread-turn="comment-2"]') !== null,
      "the thread drawn",
      { each: opened.advance }
    );
    expect(opened.naming()).toBeNull();
    // The new byline names its session to the page's set, which tells its readers a microtask
    // later.
    await act(async () => {
      client.setQueryData<CommentRead>(["comment", "comment-1"], (read) =>
        read === undefined
          ? read
          : {
              ...read,
              replies: [
                ...(read.replies ?? []),
                comment("comment-3", "Reviewed it.", {
                  author: { id: "reviewer", kind: "session" },
                  created_at: "2026-10-12T02:00:00Z",
                  reply_to: "comment-1",
                }),
              ],
            }
      );
    });
    await onRealTurns(() => opened.turn() !== null, "the reply that landed", {
      each: opened.advance,
    });
    expect(opened.turn()?.textContent).toContain("session:reviewer…");
    expect(opened.naming()).not.toBeNull();
    const before = await opened.settleNames(() => states.resolve());
    expect(opened.nameBox()?.textContent).toBe("Reviewer");
    expect(opened.nameBox() === before.nameBox).toBe(false);
    expect(drawnAgain(opened.paragraphs(), before.paragraphs)).toEqual([]);
  } finally {
    opened.restore();
  }
});

// The common case: the registry has answered for the session before the thread mounts, so no mark
// of waiting is drawn even in the commit the thread mounts in.
test("an Inbox open whose names the registry has already settled waits for none, from the commit it mounts in", async () => {
  heldStates([session]);
  const client = new QueryClient(NO_RETRY);
  client.setQueryData(agentStatesQuery(["session:planner"]).queryKey, [stateRow(session)]);
  // Any commit that put the mark on the page, even one a later commit undid before the row looks.
  const watch = new MutationObserver(() => {});
  watch.observe(document.body, {
    attributeFilter: [INBOX_OPEN_NAMING_ATTRIBUTE],
    childList: true,
    subtree: true,
  });
  const opened = openThread(commentThread, client);
  const marked = watch
    .takeRecords()
    .some(
      (record) =>
        record.type === "attributes" ||
        [...record.addedNodes].some(
          (node) =>
            node instanceof Element &&
            (node.matches(`[${INBOX_OPEN_NAMING_ATTRIBUTE}]`) ||
              node.querySelector(`[${INBOX_OPEN_NAMING_ATTRIBUTE}]`) !== null)
        )
    );
  watch.disconnect();
  try {
    expect(marked).toBe(false);
    expect(opened.naming()).toBeNull();
    expect(opened.turn()?.textContent).toContain("Planner");
    await onRealTurns(() => opened.targets().length > 0, "the thread's paint targets", {
      each: opened.advance,
    });
    opened.bylinesInView();
    opened.paintTargets(160);
    expect(opened.paint.mark).toHaveBeenCalledWith(
      "dispatch.inbox.open",
      expect.objectContaining({ duration_ms: 60, render_source: "element" })
    );
  } finally {
    opened.restore();
  }
});

// A turn head wraps its line, so inside an Inbox result the byline's name is an inline box, which
// breaks across lines as the name's words do, inside the link it keeps, with the link's colour and
// underline as the words take them; Chromium times a positioned inline box apart from its block.
// happy-dom lays out nothing, so this reads the element and its classes, and the facts row reads
// the drawing.
test("a turn head's byline name inside an Inbox result is an inline positioned box in its link, which breaks as its words do", async () => {
  heldStates([session]);
  const client = new QueryClient(NO_RETRY);
  client.setQueryData(agentStatesQuery(["session:planner"]).queryKey, [stateRow(session)]);
  const opened = openThread(commentThread, client);
  try {
    const box = opened.nameBox();
    const link = opened.byline()?.querySelector("a");
    expect(box?.parentElement === link).toBe(true);
    expect(box?.localName).toBe("span");
    expect(box?.className).toBe(WRAPPING_NAME_CLASS);
    expect(box?.getAttribute("elementtiming")).toStartWith(opened.prefix);
    expect(box?.textContent).toBe(link?.textContent);
    // The name's words stand in the box itself, with no box of their own, so the link's
    // underline and colour reach them, as they reach the link's own words outside an Inbox result.
    expect(box?.children.length).toBe(0);
    expect(link?.className).not.toContain(BYLINE_LINK_GROUP);
    expect(opened.byline()?.querySelector(`[${BYLINE_TAIL_ATTRIBUTE}]`)).toBeNull();
  } finally {
    opened.restore();
  }
});

test("a selected Agent root the list holds draws from the list with no read by root", async () => {
  listed([session]);
  const reads = spyOn(api, "listAgentMessages").mockImplementation(async () =>
    listedOnce("Listed words")
  );
  restores.push(reads);
  const client = renderCard(plannerAgentRow({ unread_reply_ids: [] }));
  await screen.findByText("Listed words");
  await act(() => client.invalidateQueries({ queryKey: agentMessagesQuery("planner").queryKey }));
  await waitFor(() => expect(reads).toHaveBeenCalledTimes(2));
  expect(reads.mock.calls.map(([sessionId, , root]) => [sessionId, root])).toEqual([
    ["planner", undefined],
    ["planner", undefined],
  ]);
});

test("a selected Agent root starts its refresh by root without waiting for the post-mark list answer", async () => {
  listed([session]);
  const intersections = installIntersectionObserver();
  const markAnswer = Promise.withResolvers<UserAgentState>();
  const listAnswer = Promise.withResolvers<MessageRead[]>();
  const rootAnswer = Promise.withResolvers<MessageRead[]>();
  const initial: MessageRead[] = [
    {
      message: message("message-1", "The question"),
      replies: [
        message("reply-1", "Before the read mark", {
          author: { id: "planner", kind: "session" },
          created_at: "2026-10-12T01:00:00Z",
          in_reply_to: "message-1",
        }),
      ],
    },
    { message: message("other-root", "Another conversation"), replies: [] },
  ];
  let refreshing = false;
  const starts: { root: string | undefined; at: number }[] = [];
  const reads = spyOn(api, "listAgentMessages").mockImplementation(async (_s, _p, root) => {
    starts.push({ root, at: Date.now() });
    if (!refreshing) return initial;
    return root === undefined ? listAnswer.promise : rootAnswer.promise;
  });
  const mark = answerAgentStates().mockReturnValue(markAnswer.promise);
  restores.push(reads, mark);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(userAgentStateQuery().queryKey, { planner: { unread_replies: 1 } });
  trackQueryFetches(client);
  renderCard(plannerAgentRow(), client);
  try {
    await screen.findByText("Before the read mark");
    const box = await screen.findByRole("textbox", { name: "Comment" });
    const user = userEvent.setup();
    await user.click(box);
    await user.paste("Keep this draft");
    const watched = newestReplyWatch(intersections);
    await onFakeClock(async () => {
      await dwellOn(intersections, watched);
      await onRealTurns(() => mark.mock.calls.length === 1, "the reply read mark to start", {
        each: () => act(() => jest.advanceTimersByTime(1)),
      });
      expect(reads.mock.calls.map(([, , root]) => root)).toEqual([undefined]);
      await act(async () => markAnswer.resolve({ unread_replies: 0 }));
      await onRealTurns(
        () => client.getQueryData(userAgentStateQuery().queryKey)?.planner?.unread_replies === 0,
        "the reply read mark to land",
        { each: () => act(() => jest.advanceTimersByTime(1)) }
      );
      await act(async () => {
        focusManager.setFocused(false);
        focusManager.setFocused(true);
      });
      await jump(100);
      expect(reads.mock.calls.map(([, , root]) => root)).toEqual([undefined]);
      expect(
        document.querySelector('[data-inbox-thread-turn="reply-1"]')?.parentElement === watched
      ).toBe(true);
      const rootOptions = agentConversationQuery("planner", "message-1");
      expect(client.getQueryData(rootOptions.queryKey)?.map((row) => row.message.id)).toEqual([
        "message-1",
      ]);
      expect(client.getQueryState(rootOptions.queryKey)?.fetchStatus).toBe("idle");
      const before = starts.length;
      refreshing = true;
      const targets = agentWithdrawalTargets();
      const firstAt = Date.now();
      act(() => refreshQueries(client, targets));
      expect(starts.slice(before)).toEqual([
        { root: undefined, at: firstAt },
        { root: "message-1", at: firstAt },
      ]);
      expect(screen.getByText("Before the read mark")).toBeInTheDocument();
      await act(async () => rootAnswer.resolve(listedOnce("Updated without the list answer")));
      await onRealTurns(
        () => screen.queryByText("Updated without the list answer") !== null,
        "the root answer to draw while the list is out",
        { each: () => act(() => jest.advanceTimersByTime(1)) }
      );
      expect(screen.getByRole("textbox", { name: "Comment" })).toBe(box);
      expect(box).toHaveValue("Keep this draft");
      expect(box).toHaveFocus();
      await act(async () => listAnswer.resolve([]));
      await onRealTurns(
        () => client.getQueryState(agentMessagesQuery("planner").queryKey)?.fetchStatus === "idle",
        "the list answer to land",
        { each: () => act(() => jest.advanceTimersByTime(1)) }
      );
      const second = starts.length;
      act(() => refreshQueries(client, targets));
      expect(starts).toHaveLength(second);
      const remaining = firstAt + MIN_REFETCH_INTERVAL_MS - Date.now();
      await jump(remaining - 2);
      expect(starts).toHaveLength(second);
      await jump(0);
      expect(starts.slice(second)).toEqual([
        { root: undefined, at: firstAt + MIN_REFETCH_INTERVAL_MS },
        { root: "message-1", at: firstAt + MIN_REFETCH_INTERVAL_MS },
      ]);
      expect(screen.getByText("Updated without the list answer")).toBeInTheDocument();
      expect(box).toHaveValue("Keep this draft");
      expect(box).toHaveFocus();
    });
  } finally {
    cleanup();
    client.clear();
    intersections.restore();
    focusManager.setFocused(undefined);
  }
});

test("a selected Agent root starts no read by root before or after a refused read mark", async () => {
  listed([session]);
  const intersections = installIntersectionObserver();
  const pending = Promise.withResolvers<UserAgentState>();
  const reads = spyOn(api, "listAgentMessages").mockResolvedValue([
    {
      message: message("message-1", "The question"),
      replies: [
        message("reply-1", "Unread reply", {
          author: { id: "planner", kind: "session" },
          in_reply_to: "message-1",
        }),
      ],
    },
  ]);
  const mark = answerAgentStates().mockReturnValue(pending.promise);
  restores.push(reads, mark);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(userAgentStateQuery().queryKey, { planner: { unread_replies: 1 } });
  trackQueryFetches(client);
  renderCard(plannerAgentRow(), client);
  try {
    await screen.findByText("Unread reply");
    expect(mark).not.toHaveBeenCalled();
    expect(reads.mock.calls.map(([, , root]) => root)).toEqual([undefined]);
    const watched = newestReplyWatch(intersections);
    await onFakeClock(async () => {
      await dwellOn(intersections, watched);
      await onRealTurns(() => mark.mock.calls.length === 1, "the reply read mark to start", {
        each: () => act(() => jest.advanceTimersByTime(1)),
      });
      expect(reads.mock.calls.map(([, , root]) => root)).toEqual([undefined]);
      act(() => refreshQueries(client, agentWithdrawalTargets()));
      await jump(0);
      expect(reads.mock.calls.map(([, , root]) => root)).toEqual([undefined, undefined]);
      await act(async () =>
        pending.reject(new ApiError(403, { code: "MARK_FORBIDDEN", error: "Read mark refused" }))
      );
      await jump(MIN_REFETCH_INTERVAL_MS);
      act(() => refreshQueries(client, agentWithdrawalTargets()));
      await jump(0);
      expect(reads.mock.calls.map(([, , root]) => root)).toEqual([undefined, undefined, undefined]);
      expect(screen.getByText("Unread reply")).toBeInTheDocument();
    });
  } finally {
    cleanup();
    client.clear();
    intersections.restore();
  }
});

test("a selected Agent root whose mark landed still reads by root if a list-only refresh drops it", async () => {
  listed([session]);
  const intersections = installIntersectionObserver();
  let dropped = false;
  const reads = spyOn(api, "listAgentMessages").mockImplementation(async (_s, _p, root) => {
    if (root === "message-1") return listedOnce("Fetched after list-only drop");
    if (dropped) return [];
    return [
      {
        message: message("message-1", "The question"),
        replies: [
          message("reply-1", "Before list-only drop", {
            author: { id: "planner", kind: "session" },
            in_reply_to: "message-1",
          }),
        ],
      },
    ];
  });
  const mark = answerAgentStates().mockResolvedValue({ unread_replies: 0 });
  restores.push(reads, mark);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(userAgentStateQuery().queryKey, { planner: { unread_replies: 1 } });
  renderCard(plannerAgentRow(), client);
  try {
    await screen.findByText("Before list-only drop");
    const watched = newestReplyWatch(intersections);
    await onFakeClock(async () => {
      await dwellOn(intersections, watched);
      await onRealTurns(
        () => client.getQueryData(userAgentStateQuery().queryKey)?.planner?.unread_replies === 0,
        "the reply read mark to land",
        { each: () => act(() => jest.advanceTimersByTime(1)) }
      );
    });
    dropped = true;
    await act(() =>
      client.refetchQueries({ exact: true, queryKey: agentMessagesQuery("planner").queryKey })
    );
    await screen.findByText("Fetched after list-only drop");
    expect(screen.queryByText("Before list-only drop")).toBeNull();
  } finally {
    cleanup();
    client.clear();
    intersections.restore();
  }
});

test("a selected Agent root's landed read mark is forgotten when another conversation is selected", async () => {
  listed([session]);
  const intersections = installIntersectionObserver();
  const reads = spyOn(api, "listAgentMessages").mockResolvedValue([
    {
      message: message("message-1", "First question"),
      replies: [
        message("reply-1", "First reply", {
          author: { id: "planner", kind: "session" },
          in_reply_to: "message-1",
        }),
      ],
    },
    { message: message("message-2", "Second question"), replies: [] },
  ]);
  const mark = answerAgentStates().mockResolvedValue({ unread_replies: 0 });
  restores.push(reads, mark);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(userAgentStateQuery().queryKey, { planner: { unread_replies: 1 } });
  trackQueryFetches(client);
  const first = plannerAgentRow();
  const second = agentRow("message-2", {
    ...first,
    thread_id: "message-2",
    unread: false,
    unread_count: 0,
    unread_reply_ids: [],
  });
  const tree = (thread: MyReplyRow): ReactNode => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <ThreadBody thread={thread} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(first));
  try {
    await screen.findByText("First reply");
    const watched = newestReplyWatch(intersections);
    await onFakeClock(async () => {
      await dwellOn(intersections, watched);
      await onRealTurns(
        () => client.getQueryData(userAgentStateQuery().queryKey)?.planner?.unread_replies === 0,
        "the reply read mark to land",
        { each: () => act(() => jest.advanceTimersByTime(1)) }
      );
      view.rerender(tree(second));
      await jump(0);
      view.rerender(tree({ ...first, unread: false, unread_count: 0, unread_reply_ids: [] }));
      await jump(MIN_REFETCH_INTERVAL_MS);
      act(() => refreshQueries(client, agentWithdrawalTargets()));
      await jump(0);
      expect(reads.mock.calls.map(([, , root]) => root)).toEqual([undefined, undefined]);
      expect(screen.getByText("First reply")).toBeInTheDocument();
    });
  } finally {
    view.unmount();
    client.clear();
    intersections.restore();
  }
});

test("a selected Agent root keeps its newer focused answer when an earlier list request answers last", async () => {
  listed([session]);
  const intersections = installIntersectionObserver();
  const older = Promise.withResolvers<MessageRead[]>();
  let stage: "listed" | "evicted" | "older list" | "newer focused" | "live focused" = "listed";
  const answer = (body: string): MessageRead[] => [
    {
      message: message("message-1", "The question"),
      replies: [
        message("reply-1", body, {
          author: { id: "planner", kind: "session" },
          created_at: "2026-10-12T01:00:00Z",
          in_reply_to: "message-1",
        }),
      ],
    },
  ];
  const reads = spyOn(api, "listAgentMessages").mockImplementation(async (_s, _p, root) => {
    if (root === undefined) {
      if (stage === "listed") return answer("Listed reply");
      if (stage === "live focused") return [];
      return older.promise;
    }
    return answer(stage === "live focused" ? "Live focused reply" : "Newer focused reply");
  });
  restores.push(reads);
  const client = renderCard(plannerAgentRow());
  const listKey = agentMessagesQuery("planner").queryKey;
  const focusedKey = agentConversationQuery("planner", "message-1").queryKey;
  const mutations: string[] = [];
  const observer = new MutationObserver(() => mutations.push(document.body.textContent ?? ""));
  try {
    await screen.findByText("Listed reply");
    const box = await screen.findByRole("textbox", { name: "Comment" });
    const user = userEvent.setup();
    await user.click(box);
    await user.paste("Keep this draft");
    stage = "evicted";
    reads.mockImplementationOnce(async () => []);
    await act(() => client.invalidateQueries({ exact: true, queryKey: listKey }));
    await screen.findByText("Newer focused reply");
    stage = "older list";
    let late: Promise<void> | undefined;
    act(() => {
      late = client.refetchQueries({ exact: true, queryKey: listKey });
    });
    await waitFor(() => expect(client.getQueryState(listKey)?.fetchStatus).toBe("fetching"));
    stage = "newer focused";
    await act(() => client.refetchQueries({ exact: true, queryKey: focusedKey }));
    expect(screen.getByText("Newer focused reply")).toBeInTheDocument();
    const newest = document.querySelector('[data-inbox-thread-turn="reply-1"]');
    const watched = newest?.parentElement;
    if (newest === null || watched === null || watched === undefined) {
      throw new Error("The newest reply has no watched wrapper");
    }
    expect(intersections.observed()).toContain(watched);
    expect(newest).toHaveAttribute("data-inbox-thread-unread");
    observer.observe(document.body, { characterData: true, childList: true, subtree: true });
    await act(async () => {
      older.resolve(answer("Stale listed reply"));
      await late;
    });
    await waitFor(() => expect(client.getQueryState(listKey)?.fetchStatus).toBe("idle"));
    expect(screen.getByText("Newer focused reply")).toBeInTheDocument();
    expect(screen.queryByText("Stale listed reply")).toBeNull();
    expect(mutations.some((text) => text.includes("Stale listed reply"))).toBe(false);
    expect(document.querySelector('[data-inbox-thread-turn="reply-1"]')).toBe(newest);
    expect(intersections.observed()).toContain(watched);
    expect(newest).toHaveAttribute("data-inbox-thread-unread");
    expect(screen.getByRole("textbox", { name: "Comment" })).toBe(box);
    expect(box).toHaveValue("Keep this draft");
    expect(box).toHaveFocus();
    await act(async () => {
      client.setQueriesData<MessageRead[]>({ queryKey: listKey }, (cached) =>
        cached?.map((row) => ({
          ...row,
          message: {
            ...row.message,
            body: "Corrected question",
            edited_at: "2026-10-12T02:00:00Z",
          },
        }))
      );
    });
    await screen.findByText("Corrected question");
    expect(screen.getByText("Newer focused reply")).toBeInTheDocument();
    expect(screen.queryByText("Stale listed reply")).toBeNull();
    const cancelled = Promise.withResolvers<MessageRead[]>();
    reads.mockImplementationOnce(async () => cancelled.promise);
    act(() => {
      void client.refetchQueries({ exact: true, queryKey: listKey });
    });
    await waitFor(() => expect(client.getQueryState(listKey)?.fetchStatus).toBe("fetching"));
    await act(() => client.cancelQueries({ exact: true, queryKey: listKey }));
    expect(screen.getByText("Newer focused reply")).toBeInTheDocument();
    await act(async () => cancelled.resolve(answer("Cancelled listed reply")));
    expect(screen.getByText("Newer focused reply")).toBeInTheDocument();
    expect(screen.queryByText("Cancelled listed reply")).toBeNull();
    stage = "live focused";
    await act(() => client.invalidateQueries({ queryKey: listKey }));
    await screen.findByText("Live focused reply");
    expect(screen.queryByText("Stale listed reply")).toBeNull();
    expect(box).toHaveValue("Keep this draft");
    expect(box).toHaveFocus();
  } finally {
    observer.disconnect();
    cleanup();
    client.clear();
    intersections.restore();
  }
});

test("a selected Agent root returns to a later-started list answer and stops refreshing by root", async () => {
  listed([session]);
  let stage: "listed" | "evicted" | "listed again" = "listed";
  const reads = spyOn(api, "listAgentMessages").mockImplementation(async (_s, _p, root) => {
    if (root !== undefined) return listedOnce("Focused words");
    if (stage === "evicted") return [];
    return listedOnce(stage === "listed" ? "Listed words" : "Listed again");
  });
  restores.push(reads);
  const client = renderCard(plannerAgentRow({ unread_reply_ids: [] }));
  const options = agentMessagesQuery("planner");
  await screen.findByText("Listed words");
  stage = "evicted";
  await act(() => client.invalidateQueries({ queryKey: options.queryKey }));
  await screen.findByText("Focused words");
  const other = new QueryObserver(client, { ...options, staleTime: Number.POSITIVE_INFINITY });
  const unsubscribe = other.subscribe(() => undefined);
  try {
    stage = "listed again";
    await act(() => other.refetch());
    await screen.findByText("Listed again");
    expect(screen.queryByText("Focused words")).toBeNull();
    const before = reads.mock.calls.length;
    await act(() => client.invalidateQueries({ queryKey: options.queryKey }));
    expect(screen.getByText("Listed again")).toBeInTheDocument();
    expect(reads.mock.calls.slice(before).map(([, , root]) => root)).toEqual([undefined]);
  } finally {
    unsubscribe();
  }
});

test("a selected Agent root keeps a deep-equal later list answer over an earlier focused request", async () => {
  listed([session]);
  let stage: "listed" | "evicted" | "listed again" | "focused out" = "listed";
  const earlier = Promise.withResolvers<MessageRead[]>();
  const reads = spyOn(api, "listAgentMessages").mockImplementation(async (_s, _p, root) => {
    if (root !== undefined) {
      return stage === "focused out" ? earlier.promise : listedOnce("Focused words");
    }
    return stage === "evicted" ? [] : listedOnce("Listed words");
  });
  restores.push(reads);
  const client = renderCard(plannerAgentRow({ unread_reply_ids: [] }));
  const listKey = agentMessagesQuery("planner").queryKey;
  const focusedOptions = agentConversationQuery("planner", "message-1");
  await screen.findByText("Listed words");
  stage = "evicted";
  await act(() => client.invalidateQueries({ queryKey: listKey }));
  await screen.findByText("Focused words");
  stage = "listed again";
  await act(() => client.refetchQueries({ exact: true, queryKey: listKey }));
  await screen.findByText("Listed words");
  const before = client.getQueryData(listKey);
  stage = "focused out";
  let pending: Promise<MessageRead[]> | undefined;
  act(() => {
    pending = client.fetchQuery(focusedOptions);
  });
  await waitFor(() =>
    expect(client.getQueryState(focusedOptions.queryKey)?.fetchStatus).toBe("fetching")
  );
  await act(() => client.refetchQueries({ exact: true, queryKey: listKey }));
  expect(client.getQueryData(listKey) === before).toBe(true);
  expect(screen.getByText("Listed words")).toBeInTheDocument();
  await act(async () => {
    earlier.resolve(listedOnce("Earlier focused words"));
    await pending;
  });
  expect(screen.getByText("Listed words")).toBeInTheDocument();
  expect(screen.queryByText("Earlier focused words")).toBeNull();
});

test("a selected Agent root draws a replacement list request after cancelling its earlier refetch", async () => {
  listed([session]);
  const cancelled = Promise.withResolvers<MessageRead[]>();
  let stage: "listed" | "evicted" | "out" | "replacement" = "listed";
  const reads = spyOn(api, "listAgentMessages").mockImplementation(async (_s, _p, root) => {
    if (root !== undefined) return listedOnce("Focused words");
    if (stage === "evicted") return [];
    if (stage === "out") return cancelled.promise;
    return listedOnce(stage === "listed" ? "Listed words" : "Replacement listed words");
  });
  restores.push(reads);
  const client = renderCard(plannerAgentRow({ unread_reply_ids: [] }));
  const listKey = agentMessagesQuery("planner").queryKey;
  const focusedKey = agentConversationQuery("planner", "message-1").queryKey;
  await screen.findByText("Listed words");
  stage = "evicted";
  await act(() => client.invalidateQueries({ queryKey: listKey }));
  await screen.findByText("Focused words");
  stage = "out";
  act(() => {
    void client.refetchQueries({ exact: true, queryKey: listKey });
  });
  await waitFor(() => expect(client.getQueryState(listKey)?.fetchStatus).toBe("fetching"));
  await act(() => client.refetchQueries({ exact: true, queryKey: focusedKey }));
  stage = "replacement";
  await act(() => client.refetchQueries({ exact: true, queryKey: listKey }));
  expect(screen.getByText("Replacement listed words")).toBeInTheDocument();
  expect(screen.queryByText("Focused words")).toBeNull();
  await act(async () => cancelled.resolve(listedOnce("Cancelled listed words")));
  expect(screen.getByText("Replacement listed words")).toBeInTheDocument();
  expect(screen.queryByText("Cancelled listed words")).toBeNull();
});

for (const outcome of ["refused", "not offered"] as const) {
  test(`a selected Agent root whose focused answer owns the pane stays ${outcome} after an older list lands`, async () => {
    listed([session]);
    const older = Promise.withResolvers<MessageRead[]>();
    let failed = false;
    const reads = spyOn(api, "listAgentMessages").mockImplementation(async (_s, _p, root) => {
      if (root === undefined) return older.promise;
      if (failed) {
        if (outcome === "not offered") throw notOfferedYetError();
        throw new ApiError(403, { code: "THREAD_FORBIDDEN", error: "Access refused" });
      }
      return listedOnce("Focused words");
    });
    restores.push(reads);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const listKey = agentMessagesQuery("planner").queryKey;
    const focusedKey = agentConversationQuery("planner", "message-1").queryKey;
    client.setQueryData(listKey, []);
    renderCard(plannerAgentRow({ unread_reply_ids: [] }), client);
    await screen.findByText("Focused words");
    await act(async () => older.resolve(listedOnce("Stale listed words")));
    await waitFor(() => expect(client.getQueryState(listKey)?.fetchStatus).toBe("idle"));
    expect(screen.getByText("Focused words")).toBeInTheDocument();
    failed = true;
    await act(() => client.refetchQueries({ exact: true, queryKey: focusedKey }));
    await screen.findByText(
      outcome === "not offered"
        ? NO_ROUTE_ROLLING_RELEASE_MESSAGE
        : "Could not load this conversation."
    );
    expect(screen.queryByText("Focused words")).toBeNull();
    expect(screen.queryByText("Stale listed words")).toBeNull();
    expect(screen.queryByRole("textbox", { name: "Comment" })).toBeNull();
  });
}

for (const status of [403, 404, 500]) {
  test(`a selected Agent root out of the list whose read by root answers ${status} hides the cached turns`, async () => {
    listed([session]);
    let evicted = false;
    const reads = spyOn(api, "listAgentMessages").mockImplementation(async (_s, _p, root) => {
      if (!evicted) return listedOnce("Old authorized words");
      if (root === undefined) return [];
      throw new ApiError(status, { code: "UNAVAILABLE", error: "Cannot read this conversation" });
    });
    restores.push(reads);
    const client = renderCard(plannerAgentRow({ unread_reply_ids: [] }));
    await screen.findByText("Old authorized words");
    evicted = true;
    await act(() => client.invalidateQueries({ queryKey: agentMessagesQuery("planner").queryKey }));
    await screen.findByText("Could not load this conversation.");
    expect(screen.queryByText("Old authorized words")).toBeNull();
    expect(screen.queryByRole("textbox", { name: "Comment" })).toBeNull();
  });
}

test("a selected Agent root neither the list nor its read by root holds draws no cached turns or composer", async () => {
  listed([session]);
  let evicted = false;
  const reads = spyOn(api, "listAgentMessages").mockImplementation(async () =>
    evicted ? [] : listedOnce("Old authorized words")
  );
  restores.push(reads);
  const client = renderCard(plannerAgentRow({ unread_reply_ids: [] }));
  await screen.findByText("Old authorized words");
  evicted = true;
  await act(() => client.invalidateQueries({ queryKey: agentMessagesQuery("planner").queryKey }));
  await waitFor(() => expect(screen.queryByText("Old authorized words")).toBeNull());
  expect(reads.mock.calls.some(([, , root]) => root === "message-1")).toBe(true);
  expect(document.querySelectorAll("[data-inbox-thread-turn]")).toHaveLength(0);
  expect(screen.queryByRole("textbox", { name: "Comment" })).toBeNull();
});

test("a selected Agent root out of the list draws its read by root's delete, not the list's old words", async () => {
  listed([session]);
  let evicted = false;
  const reads = spyOn(api, "listAgentMessages").mockImplementation(async (_s, _p, root) => {
    if (!evicted) return listedOnce("Old authorized words");
    if (root === undefined) return [];
    return [
      {
        message: message("message-1", "", {
          deleted_at: "2026-10-12T01:00:00Z",
          deleted_by: { id: "alice", kind: "user" },
        }),
        replies: [],
      },
    ];
  });
  restores.push(reads);
  const client = renderCard(plannerAgentRow({ unread_reply_ids: [] }));
  await screen.findByText("Old authorized words");
  evicted = true;
  await act(() => client.invalidateQueries({ queryKey: agentMessagesQuery("planner").queryKey }));
  await waitFor(() =>
    expect(
      document.querySelector('[data-inbox-thread-turn="message-1"] [data-post-deleted]')
    ).toHaveTextContent("Deleted by")
  );
  expect(screen.queryByText("Old authorized words")).toBeNull();
});

// A read by root kept from an earlier eviction is older than a later list answer that held the
// root, here a read of the list alone as another view of the session makes it. A second eviction
// draws that list answer until its own read by root lands.
test("a selected Agent root out of the list again never draws an answer older than the list that held it", async () => {
  listed([session]);
  let stage: "listed" | "evicted" | "listed again" | "evicted again" = "listed";
  const fresh = Promise.withResolvers<MessageRead[]>();
  const reads = spyOn(api, "listAgentMessages").mockImplementation(async (_s, _p, root) => {
    switch (stage) {
      case "listed":
        return listedOnce("First words");
      case "evicted":
        return root === undefined ? [] : listedOnce("Evicted words");
      case "listed again":
        return listedOnce("Listed again");
      case "evicted again":
        return root === undefined ? [] : fresh.promise;
    }
  });
  restores.push(reads);
  const client = renderCard(plannerAgentRow({ unread_reply_ids: [] }));
  const refresh = (next: typeof stage) => {
    stage = next;
    return act(() =>
      client.invalidateQueries({ queryKey: agentMessagesQuery("planner").queryKey })
    );
  };
  await screen.findByText("First words");
  await refresh("evicted");
  await screen.findByText("Evicted words");
  stage = "listed again";
  await act(() =>
    client.refetchQueries({ exact: true, queryKey: agentMessagesQuery("planner").queryKey })
  );
  await screen.findByText("Listed again");
  const before = reads.mock.calls.length;
  await refresh("evicted again");
  await waitFor(() =>
    expect(reads.mock.calls.slice(before).some(([, , root]) => root === "message-1")).toBe(true)
  );
  expect(screen.getByText("Listed again")).toBeInTheDocument();
  expect(screen.queryByText("Evicted words")).toBeNull();
  await act(async () => fresh.resolve(listedOnce("Fresh words")));
  await screen.findByText("Fresh words");
  expect(screen.queryByText("Listed again")).toBeNull();
});

// A list answer that still leaves the root out changes nothing the conversation draws, so its turns
// are drawn again only for the read by root's answer and for a list answer that holds the root:
// a render of the unchanged turns would put the next answer's paint behind it.
test("a selected Agent root out of the list draws its turns again only for an answer that changes them", async () => {
  listed([session]);
  let stage: "listed" | "evicted" | "refresh" | "listed again" = "listed";
  const list = Promise.withResolvers<MessageRead[]>();
  const byRoot = Promise.withResolvers<MessageRead[]>();
  const reads = spyOn(api, "listAgentMessages").mockImplementation(async (_s, _p, root) => {
    switch (stage) {
      case "listed":
        return listedOnce("Listed words");
      case "evicted":
        return root === undefined ? [] : listedOnce("Focused words");
      case "refresh":
        return root === undefined ? list.promise : byRoot.promise;
      case "listed again":
        return listedOnce("Listed again");
    }
  });
  restores.push(reads);
  const client = renderCard(plannerAgentRow({ unread_reply_ids: [] }));
  const listKey = agentMessagesQuery("planner").queryKey;
  const focusedKey = agentConversationQuery("planner", "message-1").queryKey;
  await screen.findByText("Listed words");
  stage = "evicted";
  await act(() => client.invalidateQueries({ queryKey: listKey }));
  await screen.findByText("Focused words");
  stage = "refresh";
  act(() => {
    void client.invalidateQueries({ queryKey: listKey });
  });
  await waitFor(() => {
    expect(client.getQueryState(listKey)?.fetchStatus).toBe("fetching");
    expect(client.getQueryState(focusedKey)?.fetchStatus).toBe("fetching");
  });
  const layouts = spyOn(layout, "threadLayout");
  restores.push(layouts);
  await act(async () => list.resolve([]));
  await waitFor(() => expect(client.getQueryState(listKey)?.fetchStatus).toBe("idle"));
  expect(layouts).toHaveBeenCalledTimes(0);
  expect(screen.getByText("Focused words")).toBeInTheDocument();
  await act(async () => byRoot.resolve(listedOnce("Fresher focused words")));
  await screen.findByText("Fresher focused words");
  expect(layouts).toHaveBeenCalledTimes(1);
  layouts.mockClear();
  stage = "listed again";
  await act(() => client.refetchQueries({ exact: true, queryKey: listKey }));
  await screen.findByText("Listed again");
  expect(layouts).toHaveBeenCalledTimes(1);
  expect(screen.queryByText("Fresher focused words")).toBeNull();
});

// A list read sent while the read by root is already out answers after it began, so its answer
// renders the thread even where it still leaves the root out; that answer changes nothing the
// conversation draws, and a render of the unchanged turns would put the read by root's paint
// behind it.
test("a selected Agent root out of the list draws its turns for no list answer read after its read by root that still leaves it out", async () => {
  listed([session]);
  let stage: "listed" | "evicted" | "refresh" = "listed";
  const list = Promise.withResolvers<MessageRead[]>();
  const byRoot = Promise.withResolvers<MessageRead[]>();
  const reads = spyOn(api, "listAgentMessages").mockImplementation(async (_s, _p, root) => {
    switch (stage) {
      case "listed":
        return listedOnce("Listed words");
      case "evicted":
        return root === undefined ? [] : listedOnce("Focused words");
      case "refresh":
        return root === undefined ? list.promise : byRoot.promise;
    }
  });
  restores.push(reads);
  let commits = 0;
  const client = renderCard(plannerAgentRow({ unread_reply_ids: [] }), undefined, () => {
    commits += 1;
  });
  const listKey = agentMessagesQuery("planner").queryKey;
  const focusedKey = agentConversationQuery("planner", "message-1").queryKey;
  await screen.findByText("Listed words");
  stage = "evicted";
  await act(() => client.invalidateQueries({ queryKey: listKey }));
  await screen.findByText("Focused words");
  stage = "refresh";
  act(() => {
    void client.invalidateQueries({ exact: true, queryKey: focusedKey });
  });
  await waitFor(() => expect(client.getQueryState(focusedKey)?.fetchStatus).toBe("fetching"));
  act(() => {
    void client.refetchQueries({ exact: true, queryKey: listKey });
  });
  await waitFor(() => expect(client.getQueryState(listKey)?.fetchStatus).toBe("fetching"));
  const layouts = spyOn(layout, "threadLayout");
  restores.push(layouts);
  commits = 0;
  const listQuery = client.getQueryCache().find({ exact: true, queryKey: listKey });
  const notified = Promise.withResolvers<void>();
  // Queued behind the thread's observers in the notifications that carry the answer to them, so
  // once it runs a render they started is in this act's queue.
  const stop = client.getQueryCache().subscribe((event) => {
    if (event.query === listQuery && event.type === "updated" && event.action.type === "success") {
      notifyManager.schedule(notified.resolve);
    }
  });
  try {
    await act(async () => {
      list.resolve([{ message: message("message-2", "Another conversation"), replies: [] }]);
      await settled("the list answer's notifications to the thread's observers", notified.promise);
    });
  } finally {
    stop();
  }
  expect(client.getQueryState(focusedKey)?.fetchStatus).toBe("fetching");
  expect(commits, "the list answer rendered the thread").toBeGreaterThan(0);
  expect(layouts, "the turns drawn again for the list answer").toHaveBeenCalledTimes(0);
  expect(screen.getByText("Focused words")).toBeInTheDocument();
  await act(async () => byRoot.resolve(listedOnce("Fresher focused words")));
  await screen.findByText("Fresher focused words");
  expect(layouts).toHaveBeenCalledTimes(1);
});

// A refresh sends the list read, then the read by root. A list answer that lands first and still
// leaves the root out renders nothing, so the read by root's answer is not drawn behind that render
// and the reads its commit would start.
test("a selected Agent root out of the list renders nothing for a refresh's list answer that still leaves it out", async () => {
  listed([session]);
  let stage: "listed" | "evicted" | "refresh" = "listed";
  const list = Promise.withResolvers<MessageRead[]>();
  const byRoot = Promise.withResolvers<MessageRead[]>();
  const reads = spyOn(api, "listAgentMessages").mockImplementation(async (_s, _p, root) => {
    switch (stage) {
      case "listed":
        return listedOnce("Listed words");
      case "evicted":
        return root === undefined ? [] : listedOnce("Focused words");
      case "refresh":
        return root === undefined ? list.promise : byRoot.promise;
    }
  });
  restores.push(reads);
  let commits = 0;
  const client = renderCard(plannerAgentRow({ unread_reply_ids: [] }), undefined, () => {
    commits += 1;
  });
  const listKey = agentMessagesQuery("planner").queryKey;
  const focusedKey = agentConversationQuery("planner", "message-1").queryKey;
  await screen.findByText("Listed words");
  stage = "evicted";
  await act(() => client.invalidateQueries({ queryKey: listKey }));
  await screen.findByText("Focused words");
  stage = "refresh";
  act(() => {
    void client.invalidateQueries({ queryKey: listKey });
  });
  await waitFor(() => {
    expect(client.getQueryState(listKey)?.fetchStatus).toBe("fetching");
    expect(client.getQueryState(focusedKey)?.fetchStatus).toBe("fetching");
  });
  commits = 0;
  const listQuery = client.getQueryCache().find({ exact: true, queryKey: listKey });
  const notified = Promise.withResolvers<void>();
  // Queued behind the thread's observers in the notifications that carry the answer to them,
  // whenever the client's scheduler sends those, so once it runs a render they started is in
  // this act's queue.
  const stop = client.getQueryCache().subscribe((event) => {
    if (event.query === listQuery && event.type === "updated" && event.action.type === "success") {
      notifyManager.schedule(notified.resolve);
    }
  });
  try {
    await act(async () => {
      list.resolve([{ message: message("message-2", "Another conversation"), replies: [] }]);
      await settled("the list answer's notifications to the thread's observers", notified.promise);
    });
  } finally {
    stop();
  }
  expect(client.getQueryState(listKey)?.fetchStatus).toBe("idle");
  expect(commits).toBe(0);
  expect(screen.getByText("Focused words")).toBeInTheDocument();
  await act(async () => byRoot.resolve(listedOnce("Fresher focused words")));
  await screen.findByText("Fresher focused words");
  expect(commits).toBeGreaterThan(0);
});

// The list read's answer is skipped only while the thread draws the conversation by its root. After
// it drew its error line, the list's recovery changes what is drawn, even when the read by root
// answered first and the list still leaves the root out.
test("a selected Agent root out of the list draws its conversation once a failed list read recovers after its read by root", async () => {
  listed([session]);
  let stage: "listed" | "evicted" | "failing" | "recovering" = "listed";
  const recovered = Promise.withResolvers<MessageRead[]>();
  const byRoot = Promise.withResolvers<MessageRead[]>();
  const reads = spyOn(api, "listAgentMessages").mockImplementation(async (_s, _p, root) => {
    switch (stage) {
      case "listed":
        return listedOnce("Listed words");
      case "evicted":
        return root === undefined ? [] : listedOnce("Focused words");
      case "failing":
        if (root === undefined) throw new ApiError(503, { error: "service unavailable" });
        return listedOnce("Focused words");
      case "recovering":
        return root === undefined ? recovered.promise : byRoot.promise;
    }
  });
  restores.push(reads);
  const client = renderCard(plannerAgentRow({ unread_reply_ids: [] }));
  const listKey = agentMessagesQuery("planner").queryKey;
  const focusedKey = agentConversationQuery("planner", "message-1").queryKey;
  await screen.findByText("Listed words");
  stage = "evicted";
  await act(() => client.invalidateQueries({ queryKey: listKey }));
  await screen.findByText("Focused words");
  stage = "failing";
  await act(() => client.invalidateQueries({ queryKey: listKey }));
  await screen.findByText("Could not load this conversation.");
  stage = "recovering";
  act(() => {
    void client.invalidateQueries({ queryKey: listKey });
  });
  await waitFor(() => {
    expect(client.getQueryState(listKey)?.fetchStatus).toBe("fetching");
    expect(client.getQueryState(focusedKey)?.fetchStatus).toBe("fetching");
  });
  await act(async () => byRoot.resolve(listedOnce("Recovered focused words")));
  expect(screen.getByText("Could not load this conversation.")).toBeInTheDocument();
  await act(async () => {
    recovered.resolve([{ message: message("message-2", "Another conversation"), replies: [] }]);
    const notified = Promise.withResolvers<void>();
    setTimeout(notified.resolve, 0);
    await notified.promise;
  });
  expect(screen.queryByText("Could not load this conversation.")).toBeNull();
  expect(screen.getByText("Recovered focused words")).toBeInTheDocument();
});

// The same holds after the loading line: a list read reset to pending, then answered after the read
// by root, draws the conversation.
test("a selected Agent root out of the list draws its conversation once a pending list read answers after its read by root", async () => {
  listed([session]);
  let stage: "listed" | "evicted" | "reloading" = "listed";
  const reloaded = Promise.withResolvers<MessageRead[]>();
  const byRoot = Promise.withResolvers<MessageRead[]>();
  const reads = spyOn(api, "listAgentMessages").mockImplementation(async (_s, _p, root) => {
    switch (stage) {
      case "listed":
        return listedOnce("Listed words");
      case "evicted":
        return root === undefined ? [] : listedOnce("Focused words");
      case "reloading":
        return root === undefined ? reloaded.promise : byRoot.promise;
    }
  });
  restores.push(reads);
  const client = renderCard(plannerAgentRow({ unread_reply_ids: [] }));
  const listKey = agentMessagesQuery("planner").queryKey;
  const focusedKey = agentConversationQuery("planner", "message-1").queryKey;
  await screen.findByText("Listed words");
  stage = "evicted";
  await act(() => client.invalidateQueries({ queryKey: listKey }));
  await screen.findByText("Focused words");
  stage = "reloading";
  act(() => {
    void client.resetQueries({ exact: true, queryKey: listKey });
  });
  await screen.findByRole("status", { name: "Opening the conversation" });
  act(() => {
    void client.invalidateQueries({ exact: true, queryKey: focusedKey });
  });
  await waitFor(() => {
    expect(client.getQueryState(listKey)?.fetchStatus).toBe("fetching");
    expect(client.getQueryState(focusedKey)?.fetchStatus).toBe("fetching");
  });
  await act(async () => byRoot.resolve(listedOnce("Reloaded focused words")));
  expect(screen.getByRole("status", { name: "Opening the conversation" })).toBeInTheDocument();
  await act(async () => {
    reloaded.resolve([{ message: message("message-2", "Another conversation"), replies: [] }]);
    const notified = Promise.withResolvers<void>();
    setTimeout(notified.resolve, 0);
    await notified.promise;
  });
  expect(screen.queryByRole("status", { name: "Opening the conversation" })).toBeNull();
  expect(screen.getByText("Reloaded focused words")).toBeInTheDocument();
});

// While a release rolls, a build from before `root` answers a read by root with its window. The
// pane draws the root's row where that window holds it, and says the release is under way where
// it does not, never an absent conversation and never the line of a failed read.
for (const served of ["holds", "lacks"] as const) {
  test(`a selected Agent root out of the list, read from an old server's window that ${served} it, never draws absence`, async () => {
    listed([session]);
    const row = (id: string, body: string) => ({
      message: message(id, body),
      replies: [],
      unread: false,
    });
    let evicted = false;
    const requests: string[] = [];
    const transport = spyOn(globalThis, "fetch").mockImplementation((async (
      input: RequestInfo | URL
    ) => {
      requests.push(String(input));
      if (!evicted) return Response.json([row("message-1", "Listed words"), row("other", "Other")]);
      const byRoot = new URL(String(input), "http://dispatch.test").searchParams.has("root");
      return Response.json(
        byRoot && served === "holds"
          ? [row("other", "Other"), row("message-1", "Window words")]
          : [row("other", "Other")]
      );
    }) as typeof fetch);
    restores.push(transport);
    const client = renderCard(plannerAgentRow({ unread_reply_ids: [] }));
    await screen.findByText("Listed words");
    evicted = true;
    await act(() => client.invalidateQueries({ queryKey: agentMessagesQuery("planner").queryKey }));
    await screen.findByText(served === "holds" ? "Window words" : NO_ROUTE_ROLLING_RELEASE_MESSAGE);
    expect(screen.queryByText("Could not load this conversation.")).toBeNull();
    expect(screen.queryByText("Listed words")).toBeNull();
    expect(requests).toContain("/api/v1/agents/planner/messages?root=message-1");
    expect(screen.queryByText("Other")).toBeNull();
  });
}

function readReplyAcceptedAsTurn(withdrawnAt?: string): void {
  listed([session]);
  spy("listAgentMessages", [
    {
      message: message("message-1", "Have a look at the build"),
      replies: [
        message("reply-1", "Running it now.", {
          created_at: "2026-10-12T01:00:00Z",
          deliveries: [
            {
              ...messageDeliveryFields(),
              accepted_as: "user_turn",
              accepted_at: "2026-10-12T01:00:05Z",
              attempt: 1,
              created_at: "2026-10-12T01:00:01Z",
              delivery: "steer",
              envelope_id: "envelope-1",
              error: null,
              message_id: "reply-1",
              reply_id: null,
              session_id: "planner",
              state: "sent",
              ...(withdrawnAt === undefined ? {} : { withdrawn_at: withdrawnAt }),
            },
          ],
          in_reply_to: "message-1",
        }),
      ],
    } satisfies MessageRead,
  ]);
  renderCard(plannerAgentRow({ unread_reply_ids: [] }));
}

test("a reply the session took as a user turn says so and links the live view", async () => {
  readReplyAcceptedAsTurn();

  const note = await screen.findByTestId("agent-reply-accepted");
  expect(note.textContent).toBe("Taken as a turn of the live conversation.");
  const live = screen.getByRole("link", { name: "Live view" });
  expect(live.getAttribute("href")).toBe("/agents/planner/live");
});

test("a reply a stop withdrew says so in place of the taken-as-a-turn line", async () => {
  readReplyAcceptedAsTurn("2026-10-12T01:00:06Z");
  expect(await screen.findByTestId("agent-reply-withdrawn")).toHaveTextContent(
    "A stop withdrew this message before it ran."
  );
  expect(screen.queryByTestId("agent-reply-accepted")).not.toBeInTheDocument();
  expect(screen.getByRole("link", { name: "Live view" })).toHaveAttribute(
    "href",
    "/agents/planner/live"
  );
});

test("a session the live list no longer holds says so and offers no composer", async () => {
  // The reply is read as soon as the ended note shows, and only a loaded engine has drawn it by
  // then (`MarkdownBody`): the first body of a file takes the asynchronous path.
  await warmMarkdownRenderer();
  listed([]);
  spy("listAgentMessages", [
    {
      message: message("message-1", "Have a look at the build"),
      replies: [
        message("reply-1", "Looked at it.", {
          author: { id: "planner", kind: "session" },
          in_reply_to: "message-1",
        }),
      ],
    } satisfies MessageRead,
  ]);
  renderCard(plannerAgentRow());

  const ended = await screen.findByTestId("agent-session-ended");
  expect(ended.textContent).toBe("Not in the live session list — it may have ended.");
  expect(document.querySelector("[data-inbox-agent-composer]")).toBeNull();
  // The thread is still there to read, whatever became of the session.
  expect(screen.getByTestId("inbox-thread-agent").textContent).toContain("Looked at it.");
});

test("a listed session that advertises no delivery mode warns above its composer", async () => {
  listed([{ ...session, capabilities: [] }]);
  spy("listAgentMessages", [
    { message: message("message-1", "Have a look"), replies: [] } satisfies MessageRead,
  ]);
  renderCard(plannerAgentRow({ unread_reply_ids: [] }));

  await screen.findByTestId("inbox-thread-agent");
  await waitFor(() => expect(screen.getByText("Takes no messages")).toBeTruthy());
  expect(screen.getByTestId("agent-takes-no-messages").textContent).toContain(
    "records a failed attempt"
  );
});

// A list that holds only capabilities that are no delivery mode takes no message either, and the
// warning says that is why, not that the plugin cannot reach the conversation.
test("a listed session whose capabilities hold no delivery mode warns the same way", async () => {
  listed([{ ...session, capabilities: ["future-capability"] }]);
  spy("listAgentMessages", [
    { message: message("message-1", "Have a look"), replies: [] } satisfies MessageRead,
  ]);
  renderCard(plannerAgentRow({ unread_reply_ids: [] }));

  await screen.findByTestId("inbox-thread-agent");
  await waitFor(() => expect(screen.getByText("Takes no messages")).toBeTruthy());
  expect(screen.getByTestId("agent-takes-no-messages").textContent).toBe(
    "This session advertises no delivery mode, so a message sent here records a failed attempt. None of the capabilities it lists is a delivery mode this Dispatch knows."
  );
});

test("a comment thread's card draws the quote it is anchored to and the thread whole", async () => {
  // The thread is read in the commit that mounts its card, which only a loaded engine draws
  // (`MarkdownBody`): the first body of a file takes the asynchronous path.
  await warmMarkdownRenderer();
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  serveCommentThread([
    comment("comment-1", "The retry budget is too small."),
    comment("comment-2", "Agreed.", {
      author: { id: "bob", kind: "user" },
      created_at: "2026-10-12T01:00:00Z",
      reply_to: "comment-1",
    }),
  ]);
  renderCard(
    commentRow({
      anchor: {
        artifact_id: "artifact-1",
        block_id: "b-1",
        mark_id: "mark-1",
        orphaned: false,
        quote: "three attempts",
        version: 2,
      },
    })
  );

  const body = await screen.findByTestId("inbox-thread-comment");
  expect(body.querySelector("[data-inbox-thread-quote]")?.textContent).toBe("three attempts");
  expect(body.textContent).toContain("The retry budget is too small.");
  expect(body.textContent).toContain("Agreed.");
  // Written after the row's read mark, so only the reply is new.
  const turns = [...body.querySelectorAll("[data-inbox-thread-turn]")];
  expect(turns[0]?.hasAttribute("data-inbox-thread-unread")).toBe(false);
  expect(turns[1]?.hasAttribute("data-inbox-thread-unread")).toBe(true);
});

function answerEarlierReads(
  body: (read: string) => Record<string, unknown> | Promise<Record<string, unknown>> | undefined
) {
  const batched = spyOn(api, "getReferenceReads").mockImplementation(async (paths) => ({
    items: await Promise.all(
      paths.map(async (read) => {
        const value = await body(read);
        return { body: value ?? {}, read, status: value === undefined ? 404 : 200 };
      })
    ),
    limit: paths.length,
    offset: 0,
    total: paths.length,
  }));
  restores.push(batched);
  return batched;
}

/** The earlier replies holding any of `inner` that the fold's nearness watch observes: the
 *  thread's body, which the page watches for its own reads on screen (`useQueriesOnScreen`),
 *  holds them too. */
function watchedReplies(viewport: IntersectionControl, ...inner: Element[]): Element[] {
  return viewport
    .observed()
    .filter(
      (card) =>
        card.hasAttribute("data-inbox-reply") && inner.some((element) => card.contains(element))
    );
}

test("resolving an earlier reply's reference does not remeasure its unchanged table cells", async () => {
  const viewport = installIntersectionObserver();
  restores.push({ mockRestore: viewport.restore });
  const map = Promise.withResolvers<ReferenceQuestions>();
  const questions = answerEarlierReads((read) =>
    read === "/api/v1/asks/ask-2" ? askRead(answeredAsk({ id: "ask-2" })) : map.promise
  );
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  serveCommentThread([
    comment("comment-1", "Root"),
    comment("older-reply", "Read #rollout.\n\n| Item | Count |\n| --- | --- |\n| Retry | 3 |", {
      created_at: "2026-10-12T00:10:00Z",
      reply_to: "comment-1",
    }),
    comment("middle-reply", "Already read", {
      created_at: "2026-10-12T00:20:00Z",
      reply_to: "comment-1",
    }),
    comment("comment-2", "Newest", {
      created_at: "2026-10-12T01:00:00Z",
      reply_to: "comment-1",
    }),
  ]);
  const rect = spyOn(HTMLTableCellElement.prototype, "getBoundingClientRect").mockImplementation(
    () => new DOMRect(0, 0, 80, 20)
  );
  restores.push(rect);
  const user = userEvent.setup();
  renderCard(commentRow());
  const body = await screen.findByTestId("inbox-thread-comment");
  await user.click(await within(body).findByRole("button", { name: "Show 1 earlier reply" }));
  const table = await within(body).findByRole("table");
  const [card] = watchedReplies(viewport, table);
  if (card === undefined) throw new Error("the earlier reply is not watched");
  await act(async () => viewport.show(card));
  await waitFor(() => expect(rect.mock.calls.length).toBeGreaterThan(0));
  await waitFor(() =>
    expect(questions).toHaveBeenCalledWith([
      "/api/v1/references/questions?id=older-reply&kind=comment",
    ])
  );
  rect.mockClear();

  await act(async () => {
    map.resolve({
      document: "spec-1",
      questions: [{ ask: "ask-2", block_id: "rollout", reference: "dispatch://CORE-1/ask/ask-2" }],
    });
  });
  await waitFor(() =>
    expect(body.querySelector('[data-dispatch-ref="dispatch://CORE-1/ask/ask-2"]')).not.toBeNull()
  );
  await act(async () => {
    await nextFrame();
    await nextFrame();
  });
  expect(rect.mock.calls).toHaveLength(0);
});

test("an expanded earlier reply waits until it comes into view to read its references", async () => {
  const viewport = installIntersectionObserver();
  restores.push({ mockRestore: viewport.restore });
  const questions = spyOn(api, "getReferenceQuestions").mockRejectedValue(new ApiError(404, {}));
  restores.push(questions);
  const batched = answerEarlierReads(() => undefined);
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  serveCommentThread([
    comment("comment-1", "Root"),
    comment("earlier", "Earlier says #rollout.", {
      created_at: "2026-10-12T00:10:00Z",
      reply_to: "comment-1",
    }),
    comment("middle-reply", "Already read", {
      created_at: "2026-10-12T00:20:00Z",
      reply_to: "comment-1",
    }),
    comment("comment-2", "Newest says #rollout.", {
      created_at: "2026-10-12T01:00:00Z",
      reply_to: "comment-1",
    }),
  ]);
  const user = userEvent.setup();
  renderCard(commentRow());
  await waitFor(() => expect(questions.mock.calls).toEqual([["comment", "comment-2"]]));
  await user.click(await screen.findByRole("button", { name: "Show 1 earlier reply" }));
  const body = await screen.findByText("Earlier says #rollout.");
  expect(questions.mock.calls).toEqual([["comment", "comment-2"]]);
  expect(batched.mock.calls).toHaveLength(0);
  const [card] = watchedReplies(viewport, body);
  if (card === undefined) throw new Error("the earlier reply is not watched");
  await act(async () => viewport.show(card));
  await waitFor(() =>
    expect(batched).toHaveBeenCalledWith(["/api/v1/references/questions?id=earlier&kind=comment"])
  );
  expect(questions.mock.calls).toEqual([["comment", "comment-2"]]);
});

const snippetURL = "https://github.com/acme/widgets/blob/main/guide.ts#L1-L3";
const pullURL = "https://github.com/acme/widgets/pull/42";

function cachedThread(id: string, firstBody: string) {
  const timing = (at: string) => ({ created_at: `2026-10-12T${at}:00Z`, reply_to: id });
  return {
    comment: comment(id, `Root ${id}`),
    replies: [
      comment(`${id}-earlier`, firstBody, timing("00:10")),
      comment(`${id}-middle`, "Already read", timing("00:20")),
      comment(`${id}-newest`, "Newest", timing("01:00")),
    ],
  };
}

test.each(["before", "after"] as const)(
  "a worded Dispatch link keeps the same focused node and selection made %s viewport entry",
  async (when) => {
    const viewport = installIntersectionObserver();
    restores.push({ mockRestore: viewport.restore });
    spy("getIssue", { closed_at: null });
    const data = cachedThread(
      "comment-1",
      "[A stable written link](dispatch://CORE-1/comment/comment-1)."
    );
    const read = serveCommentThread([data.comment, ...data.replies]);
    renderCard(commentRow());
    await userEvent
      .setup()
      .click(await screen.findByRole("button", { name: "Show 1 earlier reply" }));
    const link = await screen.findByRole("link", { name: "A stable written link" });
    const [card] = watchedReplies(viewport, link);
    if (card === undefined) throw new Error("the reply is not watched");
    if (when === "after") await act(async () => viewport.show(card));
    const text = [...link.childNodes].find((node) => node instanceof Text);
    const selection = document.getSelection();
    if (!(text instanceof Text) || selection === null) throw new Error("missing selectable words");
    try {
      link.focus();
      expect(link).toHaveFocus();
      selection.setBaseAndExtent(text, 14, text, 0);
      expect(selection.toString()).toBe("A stable writt");

      if (when === "before") await act(async () => viewport.show(card));

      expect(viewport.observed()).not.toContain(card);
      expect(link.contains(text)).toBe(true);
      expect(selection.toString()).toBe("A stable writt");
      expect(selection.anchorNode === text && selection.focusNode === text).toBe(true);
      expect(selection.anchorOffset).toBe(14);
      expect(selection.focusOffset).toBe(0);
      expect(link).toHaveFocus();
      expect(link.textContent).toBe("A stable written link");
      expect(read).toHaveBeenCalledTimes(1);
    } finally {
      selection.removeAllRanges();
    }
  }
);

for (const kind of ["snippet", "pull request"] as const) {
  test(`an offscreen earlier reply holds its GitHub ${kind} preview`, async () => {
    const viewport = installIntersectionObserver();
    restores.push({ mockRestore: viewport.restore });
    const snippet = spyOn(api, "getGitHubSnippet").mockResolvedValue({
      metadata: { deadline: Date.now() + 60_000, repositoryId: "30" },
      snippet: {
        commit: "0123456789abcdef0123456789abcdef01234567",
        lines: ["const line = 1;"],
        path: "guide.ts",
      },
    });
    const pull = spyOn(api, "githubRest").mockResolvedValue(
      Response.json({ title: "Proposed update" })
    );
    restores.push(snippet, pull);
    spy("getIssue", { closed_at: null });
    const href = kind === "snippet" ? snippetURL : pullURL;
    const data = cachedThread("comment-1", href);
    serveCommentThread([data.comment, ...data.replies]);
    renderCard(commentRow());
    await userEvent
      .setup()
      .click(await screen.findByRole("button", { name: "Show 1 earlier reply" }));
    const card = await waitFor(() => {
      const watched = viewport
        .observed()
        .find((entry) => entry.getAttribute("data-inbox-reply") === "comment-1-earlier");
      if (watched === undefined || watched.querySelector(".dispatch-markdown a") === null) {
        throw new Error("the watched reply has not painted its link");
      }
      return watched;
    });
    expect(snippet.mock.calls).toHaveLength(0);
    expect(pull.mock.calls).toHaveLength(0);
    await act(async () => viewport.show(card));
    if (kind === "snippet") {
      expect(await screen.findByText("const line = 1;")).toBeTruthy();
      expect(snippet.mock.calls).toHaveLength(1);
      expect(pull.mock.calls).toHaveLength(0);
    } else {
      expect(await screen.findByText("Proposed update")).toBeTruthy();
      expect(pull.mock.calls).toEqual([["/repos/acme/widgets/issues/42"]]);
      expect(snippet.mock.calls).toHaveLength(0);
    }
  });
}

test("a near Inbox reply reads its snippet without replacing a focused link", async () => {
  const viewport = installIntersectionObserver();
  restores.push({ mockRestore: viewport.restore });
  const href = "https://github.com/acme/focus/blob/main/guide.ts#L1";
  const snippet = spyOn(api, "getGitHubSnippet").mockResolvedValue({
    metadata: { deadline: Date.now() + 60_000, repositoryId: "32" },
    snippet: {
      commit: "0123456789abcdef0123456789abcdef01234567",
      lines: ["const afterFocus = true;"],
      path: "guide.ts",
    },
  });
  restores.push(snippet);
  spy("getIssue", { closed_at: null });
  const data = cachedThread("comment-1", `${href}\n\n[Plain link](https://example.test/plain)`);
  serveCommentThread([data.comment, ...data.replies]);
  renderCard(commentRow());
  const user = userEvent.setup();
  await user.click(await screen.findByRole("button", { name: "Show 1 earlier reply" }));
  const anchor = await screen.findByRole("link", { name: href });
  const plain = await screen.findByRole("link", { name: "Plain link" });
  const [card] = watchedReplies(viewport, anchor);
  if (!(card instanceof HTMLElement)) throw new Error("missing held reply");
  anchor.focus();
  expect(anchor).toHaveFocus();
  expect(snippet).not.toHaveBeenCalled();
  await act(async () => viewport.show(card));
  expect(snippet).toHaveBeenCalledTimes(1);
  expect(anchor.isConnected).toBe(true);
  expect(anchor).toHaveFocus();
  const code = await screen.findByText("const afterFocus = true;");
  expect(code.closest("figure")?.querySelector("a")).toBeNull();
  expect(within(card).getAllByRole("link", { name: href })).toEqual([anchor]);
  await user.tab();
  expect(plain).toHaveFocus();
  expect(code.isConnected).toBe(true);
  expect(anchor.isConnected).toBe(true);
});

test("an offscreen earlier reply does not load a Markdown image until near", async () => {
  const viewport = installIntersectionObserver();
  restores.push({ mockRestore: viewport.restore });
  const src = "https://example.test/viewport-image.png";
  spy("getIssue", { closed_at: null });
  const data = cachedThread("comment-1", `![Viewport diagram](${src})`);
  serveCommentThread([data.comment, ...data.replies]);
  renderCard(commentRow());
  await userEvent
    .setup()
    .click(await screen.findByRole("button", { name: "Show 1 earlier reply" }));
  const picture = await screen.findByRole("img", { name: "Viewport diagram" });
  const [card] = watchedReplies(viewport, picture);
  if (card === undefined) throw new Error("the earlier reply is not watched");
  expect(picture).not.toHaveAttribute("src");
  await act(async () => viewport.show(card));
  await waitFor(() =>
    expect(screen.getByRole("img", { name: "Viewport diagram" })).toHaveAttribute("src", src)
  );
});

function PausedPageReads() {
  usePageReadsPending(true);
  return null;
}

function MarginReferenceRead() {
  useReferenceQuery(commentQuery("margin"));
  return null;
}

for (const paused of [false, true]) {
  test(`a near reply reads with the page loader ${paused ? "paused" : "unpaused"}`, async () => {
    const viewport = installIntersectionObserver();
    restores.push({ mockRestore: viewport.restore });
    const batched = answerEarlierReads(() => undefined);
    spy("getIssue", { closed_at: null });
    const data = cachedThread("comment-1", "Earlier says #rollout.");
    serveCommentThread([data.comment, ...data.replies]);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
    const draw = (margin: boolean) => (
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <PageReadTogether page="/inbox">
            {paused ? <PausedPageReads /> : null}
            {margin ? (
              <MarginReadTogether gathered>
                <MarginReferenceRead />
              </MarginReadTogether>
            ) : null}
            <ThreadBody thread={commentRow()} />
          </PageReadTogether>
        </QueryClientProvider>
      </MemoryRouter>
    );
    const view = render(draw(false));
    await userEvent
      .setup()
      .click(await screen.findByRole("button", { name: "Show 1 earlier reply" }));
    const text = await screen.findByText("Earlier says #rollout.");
    const [card] = watchedReplies(viewport, text);
    if (card === undefined) throw new Error("the earlier reply is not watched");
    await act(async () => {
      view.rerender(draw(true));
      viewport.show(card);
    });
    // The margin and the near reply ask their reads in the commit this act settled, and the
    // page's loader sends what was asked on its next zero-delay task (`ReadsTogether`), which a
    // zero-delay timer made after it follows: the row reads the loader's first turn, in which a
    // pause that still held the reads sends nothing. Frames are no such turn: happy-dom runs them
    // as immediates, which Bun runs before a zero-delay timer less than 1 ms old.
    await act(async () => {
      const loaderTurn = Promise.withResolvers<void>();
      setTimeout(loaderTurn.resolve, 0);
      await loaderTurn.promise;
    });
    const reply = "/api/v1/references/questions?id=comment-1-earlier&kind=comment";
    const paths = batched.mock.calls.map(([reads]) => [...reads].sort());
    expect(paths).toEqual([["/api/v1/comments/margin", reply]]);
  });
}

test("switching between cached threads starts each fold and viewport watch fresh", async () => {
  const viewport = installIntersectionObserver();
  restores.push({ mockRestore: viewport.restore });
  spy("getIssue", { closed_at: null });
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const draw = (id: string) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <ThreadBody
          thread={commentRow({
            thread_id: id,
            reply: { ...commentRow().reply, id: `${id}-newest` },
          })}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  for (const id of ["comment-a", "comment-b"]) {
    client.setQueryData(["comment", id], cachedThread(id, `Older ${id}`));
  }
  const view = render(draw("comment-a"));
  const user = userEvent.setup();
  const show = () => screen.getByRole("button", { name: "Show 1 earlier reply" });
  const observed = (text: HTMLElement) => watchedReplies(viewport, text)[0];
  await user.click(await screen.findByRole("button", { name: "Show 1 earlier reply" }));
  const old = await screen.findByText("Older comment-a");
  const first = observed(old);
  if (first === undefined) throw new Error("the first visit did not watch the earlier reply");
  await act(async () => viewport.show(first));
  expect(observed(old)).toBeUndefined();

  view.rerender(draw("comment-b"));
  expect(await screen.findByText("Root comment-b")).toBeTruthy();
  const bStartsClosed = screen.queryByRole("button", { name: "Show 1 earlier reply" }) !== null;
  const bEarlierMounted = screen.queryByText("Older comment-b") !== null;
  if (bStartsClosed) await user.click(show());
  expect(await screen.findByText("Older comment-b")).toBeTruthy();
  view.rerender(draw("comment-a"));
  expect(await screen.findByText("Root comment-a")).toBeTruthy();
  const aStartsClosed = screen.queryByRole("button", { name: "Show 1 earlier reply" }) !== null;
  if (aStartsClosed) await user.click(show());
  const returned = await screen.findByText("Older comment-a");

  expect({
    aStartsClosed,
    bEarlierMounted,
    bStartsClosed,
    watchesA: observed(returned) !== undefined,
  }).toEqual({ aStartsClosed: true, bEarlierMounted: false, bStartsClosed: true, watchesA: true });
});

test("editing an Inbox reply preserves the punctuation beside an ellipsized reference", async () => {
  const root = comment("comment-1", "Root");
  const reply = comment("named-reply", "Read #rollout. Before.", { reply_to: root.id });
  const ask = answeredAsk({
    id: "named-ask",
    question: "Extraordinarily long question title ".repeat(14),
  });
  spy("getIssue", { closed_at: null });
  spy("getAsk", askRead(ask));
  spy("getReferenceQuestions", {
    document: "spec-1",
    questions: [{ ask: ask.id, block_id: "rollout", reference: `dispatch://CORE-1/ask/${ask.id}` }],
  });
  serveCommentThread([root, reply]);
  const client = renderCard(commentRow());
  const link = () =>
    document.querySelector(
      '[data-inbox-thread-turn="named-reply"] a[data-dispatch-ref*="named-ask"]'
    );
  await waitFor(() => expect(link()?.textContent).toMatch(/…$/));
  const anchor = link();
  expect(anchor?.nextSibling?.textContent).toBe(" Before.");
  const edit = (body: string) =>
    act(async () => {
      client.setQueryData(["comment", root.id], { comment: root, replies: [{ ...reply, body }] });
    });
  await edit("Read #rollout. After.");
  await waitFor(() => expect(link()?.nextSibling?.textContent).toContain("After."));
  const after = link()?.nextSibling?.textContent;
  await edit("Read #rollout! Last.");
  await waitFor(() => expect(link()?.nextSibling?.textContent).toBe("! Last."));
  await act(async () => {
    client.setQueryData(["ask", ask.id], askRead({ ...ask, question: "Short" }));
  });
  await waitFor(() => expect(link()?.textContent).toBe("Short"));
  expect({ after, final: link()?.nextSibling?.textContent, kept: link() === anchor }).toEqual({
    after: " After.",
    final: "! Last.",
    kept: true,
  });
});

test("earlier replies coming into view together ask for their question maps in one request", async () => {
  const viewport = installIntersectionObserver();
  restores.push({ mockRestore: viewport.restore });
  const single = spyOn(api, "getReferenceQuestions").mockRejectedValue(new ApiError(404, {}));
  const batched = answerEarlierReads(() => undefined);
  restores.push(single);
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  serveCommentThread([
    comment("comment-1", "Root"),
    comment("earlier-1", "Read #rollout.", {
      created_at: "2026-10-12T00:05:00Z",
      reply_to: "comment-1",
    }),
    comment("earlier-2", "Check #rollout.", {
      created_at: "2026-10-12T00:10:00Z",
      reply_to: "comment-1",
    }),
    comment("middle-reply", "Already read", {
      created_at: "2026-10-12T00:20:00Z",
      reply_to: "comment-1",
    }),
    comment("comment-2", "Newest", {
      created_at: "2026-10-12T01:00:00Z",
      reply_to: "comment-1",
    }),
  ]);
  const user = userEvent.setup();
  renderCard(commentRow());
  await user.click(await screen.findByRole("button", { name: "Show 2 earlier replies" }));
  const first = await screen.findByText("Read #rollout.");
  const second = await screen.findByText("Check #rollout.");
  const cards = watchedReplies(viewport, first, second);
  expect(cards).toHaveLength(2);
  await act(async () => {
    for (const card of cards) viewport.show(card);
  });
  await waitFor(() =>
    expect(single.mock.calls.length + batched.mock.calls.length).toBeGreaterThan(0)
  );
  expect(single.mock.calls).toHaveLength(0);
  expect(batched.mock.calls.map(([paths]) => [...paths].sort())).toEqual([
    [
      "/api/v1/references/questions?id=earlier-1&kind=comment",
      "/api/v1/references/questions?id=earlier-2&kind=comment",
    ],
  ]);
});

/** What each turn of `body`'s thread reads in its head: the author, what the thread is on, and
 *  the time, on one line. */
function turnHeads(body: HTMLElement): string[] {
  return [...body.querySelectorAll("[data-inbox-thread-turn]")].map(
    (turn) => turn.querySelector("p > span")?.textContent ?? ""
  );
}

// A session's title can start with another issue's key, so each turn names the issue its thread
// is on, as a link named by the issue's key and then its title, which shows its title on hover.
test("a comment thread on an issue heads each turn with the author, on, the issue's key and the time", async () => {
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  serveCommentThread([
    comment("comment-1", "The retry budget is too small."),
    comment("comment-2", "Agreed.", {
      author: { id: "bob", kind: "user" },
      created_at: "2026-10-12T01:00:00Z",
      reply_to: "comment-1",
    }),
  ]);
  renderCard(commentRow());

  const body = await screen.findByTestId("inbox-thread-comment");
  await waitFor(() => expect(turnHeads(body)).toHaveLength(2));
  expect(turnHeads(body)).toEqual([
    expect.stringMatching(/^alice on CORE-1 · \S/),
    expect.stringMatching(/^bob on CORE-1 · \S/),
  ]);
  for (const turn of body.querySelectorAll<HTMLElement>("[data-inbox-thread-turn]")) {
    const key = within(turn).getByRole("link", { name: "CORE-1 Fix the thing" });
    expect([key.textContent, key.getAttribute("href"), key.getAttribute("title")]).toEqual([
      "CORE-1",
      "/issues/CORE-1",
      "Fix the thing",
    ]);
  }
});

test("a comment thread on a project document heads each turn with the document's name", async () => {
  spy("getComment", {
    comment: comment("comment-1", "The replay window is too short.", {
      artifact_id: "artifact-1",
      issue_key: null,
    }),
    replies: [
      comment("comment-2", "Agreed.", {
        artifact_id: "artifact-1",
        author: { id: "bob", kind: "user" },
        created_at: "2026-10-12T01:00:00Z",
        issue_key: null,
        reply_to: "comment-1",
      }),
    ],
  });
  renderCard(
    commentRow({
      anchor: {
        artifact_id: "artifact-1",
        block_id: "b-1",
        mark_id: "mark-1",
        orphaned: false,
        quote: "replay window",
        version: 1,
      },
      document: { name: "Mirror runbook", project: "CORE", slug: "mirror-runbook" },
      issue: undefined,
      ref: "/projects/CORE/documents/mirror-runbook?comment=comment-1",
    })
  );

  const body = await screen.findByTestId("inbox-thread-comment");
  await waitFor(() => expect(turnHeads(body)).toHaveLength(2));
  expect(turnHeads(body)).toEqual([
    expect.stringMatching(/^alice on Mirror runbook · \S/),
    expect.stringMatching(/^bob on Mirror runbook · \S/),
  ]);
  for (const turn of body.querySelectorAll<HTMLElement>("[data-inbox-thread-turn]")) {
    expect(within(turn).getByRole("link", { name: "Mirror runbook" }).getAttribute("href")).toBe(
      "/projects/CORE/documents/mirror-runbook"
    );
  }
});

test("an Agent thread heads each turn with the author and the time, and names nothing it is on", async () => {
  listed([session]);
  spy("listAgentMessages", [
    {
      message: message("message-1", "Have a look at the build"),
      replies: [
        message("reply-1", "Looked at it.", {
          author: { id: "planner", kind: "session" },
          created_at: "2026-10-12T01:00:00Z",
          in_reply_to: "message-1",
        }),
      ],
    } satisfies MessageRead,
  ]);
  renderCard(plannerAgentRow());

  const body = await screen.findByTestId("inbox-thread-agent");
  await waitFor(() => expect(turnHeads(body)).toHaveLength(2));
  expect(turnHeads(body)).toEqual([
    expect.stringMatching(/^alice · \S/),
    expect.stringMatching(/^Planner · \S/),
  ]);
});

/** `count` replies, each written after the comment row's read mark (`commentRow`), so the fold
 *  keeps every one of them in view, as a long unread thread's is. */
function longReplies<Post>(
  count: number,
  make: (id: string, body: string, at: string) => Post,
  body = (index: number) => `Reply ${index}.`
): Post[] {
  return Array.from({ length: count }, (_, index) =>
    make(
      `reply-${index}`,
      body(index),
      `2026-10-12T01:${String(Math.floor(index / 60)).padStart(2, "0")}:${String(index % 60).padStart(2, "0")}Z`
    )
  );
}

function longCommentThread(count: number, body?: (index: number) => string): CommentRead {
  return {
    comment: comment("comment-1", "The retry budget is too small."),
    replies: longReplies(
      count,
      (id, text, created_at) => comment(id, text, { created_at, reply_to: "comment-1" }),
      body
    ),
  } as CommentRead;
}

/** A reply of about 6,500 characters, the average of the production seed's longest comment
 *  thread, whose last words say it was drawn whole. */
const longBody = (index: number) =>
  `Reply ${index} begins. ${"Words of a long reply. ".repeat(280)}Reply ${index} ends.`;

const drawnTurns = (body: HTMLElement) => body.querySelectorAll("[data-inbox-thread-turn]").length;
const laterPlace = (body: HTMLElement) => body.querySelector("[data-inbox-open-later]");

/** Holds each frame the page asks for until `frame` runs the ones asked for so far, so a row reads
 *  each staged draw before the next one comes. */
function heldFrames(): { frame: () => void } {
  const frames = new Map<number, FrameRequestCallback>();
  let requested = 0;
  restores.push(
    spyOn(window, "requestAnimationFrame").mockImplementation((callback) => {
      requested += 1;
      frames.set(requested, callback);
      return requested;
    }),
    spyOn(window, "cancelAnimationFrame").mockImplementation((id) => {
      frames.delete(id);
    })
  );
  return {
    frame: () =>
      act(() => {
        const due = [...frames.values()];
        frames.clear();
        for (const callback of due) callback(performance.now());
      }),
  };
}

/** Runs the held frames while `body` has replies still to draw, each frame drawing more. */
function drawTheRest(body: HTMLElement, frames: { frame: () => void }): void {
  while (laterPlace(body) !== null) {
    const before = drawnTurns(body);
    frames.frame();
    expect(drawnTurns(body)).toBeGreaterThan(before);
  }
}

test("a comment thread of hundreds of replies draws its first 40, then the rest below them in the frames after", async () => {
  const frames = heldFrames();
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  spy("getComment", longCommentThread(200));
  renderCard(commentRow());

  const body = await screen.findByTestId("inbox-thread-comment");
  await waitFor(() => expect(drawnTurns(body)).toBeGreaterThan(0));
  expect(drawnTurns(body)).toBe(41);
  expect(laterPlace(body)).not.toBeNull();
  const firstReply = body.querySelector('[data-inbox-thread-turn="reply-0"]');
  drawTheRest(body, frames);
  expect(drawnTurns(body)).toBe(201);
  expect(body.querySelector('[data-inbox-thread-turn="reply-0"]')).toBe(firstReply);
});

test("a new answer of a long comment thread's read draws every reply at once", async () => {
  // No staged frame runs, so only the new answer can draw the rest.
  restores.push(spyOn(window, "requestAnimationFrame").mockImplementation(() => 0));
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  spy("getComment", longCommentThread(200));
  const client = renderCard(commentRow());

  const body = await screen.findByTestId("inbox-thread-comment");
  await waitFor(() => expect(drawnTurns(body)).toBe(41));
  act(() => {
    client.setQueryData(["comment", "comment-1"], longCommentThread(201));
  });
  expect(drawnTurns(body)).toBe(202);
  expect(laterPlace(body)).toBeNull();
});

test("an Agent conversation of hundreds of replies draws its first 40, then the rest in the frames after", async () => {
  const frames = heldFrames();
  listed([session]);
  const replies = longReplies(200, (id, body, created_at) =>
    message(id, body, {
      author: { id: "planner", kind: "session" },
      created_at,
      in_reply_to: "message-1",
    })
  );
  spy("listAgentMessages", [
    { message: message("message-1", "Have a look at the build"), replies } satisfies MessageRead,
  ]);
  renderCard(plannerAgentRow({ unread_reply_ids: replies.map(({ id }) => id) }));

  const body = await screen.findByTestId("inbox-thread-agent");
  await waitFor(() => expect(drawnTurns(body)).toBeGreaterThan(0));
  expect(drawnTurns(body)).toBe(41);
  expect(laterPlace(body)).not.toBeNull();
  drawTheRest(body, frames);
  expect(drawnTurns(body)).toBe(201);
});

test("an issue message conversation of hundreds of replies draws its first 40, then the rest in the frames after", async () => {
  const frames = heldFrames();
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  const onIssue = { issue_key: "CORE-1", target: null };
  spy("getMessage", {
    message: message("message-1", "Have a look at the build", onIssue),
    replies: longReplies(200, (id, body, created_at) =>
      message(id, body, { ...onIssue, created_at, in_reply_to: "message-1" })
    ),
  } satisfies MessageRead);
  renderCard(
    commentRow({ kind: "message", ref: "/issues/CORE-1?message=message-1", thread_id: "message-1" })
  );

  const body = await screen.findByTestId("inbox-thread-message");
  await waitFor(() => expect(drawnTurns(body)).toBeGreaterThan(0));
  expect(drawnTurns(body)).toBe(41);
  expect(laterPlace(body)).not.toBeNull();
  const firstReply = body.querySelector('[data-inbox-thread-turn="reply-0"]');
  drawTheRest(body, frames);
  expect(drawnTurns(body)).toBe(201);
  expect(body.querySelector('[data-inbox-thread-turn="reply-0"]')).toBe(firstReply);
});

// Text 14 px on 20 px lines, about 7 px a character, fills a screen of the widest layout (1440 ×
// 900) with at most 205 × 45 ≈ 9,200 characters: three replies of 6,500 are the fewest that fill
// two.
test("a comment thread of long replies draws in its first commit only the few that fill two screens, each whole", async () => {
  // No later frame runs, so what is drawn is the first draw.
  restores.push(spyOn(window, "requestAnimationFrame").mockImplementation(() => 0));
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  spy("getComment", longCommentThread(60, longBody));
  renderCard(commentRow());

  const body = await screen.findByTestId("inbox-thread-comment");
  await waitFor(() => expect(drawnTurns(body)).toBeGreaterThan(0));
  expect(drawnTurns(body)).toBe(4);
  for (const index of [0, 1, 2]) {
    expect(body.querySelector(`[data-inbox-thread-turn="reply-${index}"]`)?.textContent).toContain(
      `Reply ${index} ends.`
    );
  }
  expect(laterPlace(body)).not.toBeNull();
});

test("an Agent conversation of long replies draws in its first commit only the few that fill two screens", async () => {
  restores.push(spyOn(window, "requestAnimationFrame").mockImplementation(() => 0));
  listed([session]);
  const replies = longReplies(
    60,
    (id, body, created_at) =>
      message(id, body, {
        author: { id: "planner", kind: "session" },
        created_at,
        in_reply_to: "message-1",
      }),
    longBody
  );
  spy("listAgentMessages", [
    { message: message("message-1", "Have a look at the build"), replies } satisfies MessageRead,
  ]);
  renderCard(plannerAgentRow({ unread_reply_ids: replies.map(({ id }) => id) }));

  const body = await screen.findByTestId("inbox-thread-agent");
  await waitFor(() => expect(drawnTurns(body)).toBeGreaterThan(0));
  expect(drawnTurns(body)).toBe(4);
  expect(laterPlace(body)).not.toBeNull();
});

// A key that moves a view, and any key with Control, Meta or Alt held, draws every reply before the
// browser acts on it. In the Inbox list, outside the reading column, ArrowDown moves the selection
// to the next row: the thread is about to go, and drawing it whole then would fall in the next
// row's open.
test.each([
  [
    "an ArrowDown outside the thread's column draws no more replies",
    "column",
    "outside",
    { key: "ArrowDown" },
    41,
  ],
  [
    "an ArrowDown inside the thread's column draws every reply",
    "column",
    "inside",
    { key: "ArrowDown" },
    201,
  ],
  [
    "a key with Control held outside the thread's column draws every reply",
    "column",
    "outside",
    { ctrlKey: true, key: "f" },
    201,
  ],
  [
    "a key with Meta held outside the thread's column draws every reply",
    "column",
    "outside",
    { key: "f", metaKey: true },
    201,
  ],
  [
    "a key with Alt held outside the thread's column draws every reply",
    "column",
    "outside",
    { altKey: true, key: "f" },
    201,
  ],
  [
    "an ArrowDown beside a thread that scrolls with the page draws every reply",
    "page",
    "outside",
    { key: "ArrowDown" },
    201,
  ],
] as const)("%s", async (_, scrolls, at, key, drawn) => {
  // No staged frame runs, so only the key can draw more.
  restores.push(spyOn(window, "requestAnimationFrame").mockImplementation(() => 0));
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  spy("getComment", longCommentThread(200));
  const list = document.createElement("button");
  const box = document.createElement("div");
  if (scrolls === "column") box.setAttribute("data-inbox-pane-scroller", "");
  document.body.append(list, box);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  try {
    render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <ThreadRowCard thread={commentRow()} />
        </QueryClientProvider>
      </MemoryRouter>,
      { container: box }
    );
    const body = await screen.findByTestId("inbox-thread-comment");
    await waitFor(() => expect(drawnTurns(body)).toBe(41));
    act(() => {
      (at === "inside" ? body : list).dispatchEvent(
        new KeyboardEvent("keydown", { bubbles: true, ...key })
      );
    });
    expect(drawnTurns(body)).toBe(drawn);
  } finally {
    cleanup();
    list.remove();
    box.remove();
  }
});

/** The answered ask on CORE-1 an Inbox thread is on, with bob's reply in its thread. */
function askWithReply() {
  const ask = answeredAsk({ issue_key: "CORE-1" });
  const reply = comment("reply-1", "Shipping it tonight.", {
    ask_id: ask.id,
    author: { id: "bob", kind: "user" },
    created_at: "2026-10-12T01:00:00Z",
  });
  return { ask, read: { ...askRead(ask), replies: [reply] } };
}

/** The head of the one reply `container`'s ask thread draws: its last line, under the body. */
async function replyHead(container: HTMLElement): Promise<HTMLElement> {
  return await waitFor(() => {
    const head = container.querySelector<HTMLElement>("[data-reply] > p:last-child");
    if (head === null) throw new Error("the thread drew no reply");
    return head;
  });
}

test("an ask's reply in an Inbox thread heads its line with the author, on, the issue's key and the time", async () => {
  const { ask, read } = askWithReply();
  spy("getAsk", read);
  spy("getIssueSubscribers", []);
  renderCard(commentRow({ kind: "ask", ref: `/issues/CORE-1?ask=${ask.id}`, thread_id: ask.id }));

  const head = await replyHead(await screen.findByTestId("inbox-thread-ask"));
  expect(head.textContent).toMatch(/^bob on CORE-1 · \S/);
  const key = within(head).getByRole("link", { name: "CORE-1 Fix the thing" });
  expect([key.textContent, key.getAttribute("href"), key.getAttribute("title")]).toEqual([
    "CORE-1",
    "/issues/CORE-1",
    "Fix the thing",
  ]);
});

// Only the Inbox's thread body says what the thread is on: the issue page, the margin and every
// other surface draw the same card with the reply's head as it was.
test("the same ask card drawn without what its thread is on names no issue in its reply's head", async () => {
  const { ask, read } = askWithReply();
  spy("getIssueSubscribers", []);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <AskCard ask={ask} initialThread={read} thread="inline" variant="full" />
      </QueryClientProvider>
    </MemoryRouter>
  );

  const head = await replyHead(view.container);
  expect(head.textContent).toMatch(/^bob · \S/);
  expect(within(head).queryAllByRole("link", { name: "CORE-1 Fix the thing" })).toHaveLength(0);
});

// Only a message on an issue takes an edit or a delete (409 NOT_AN_ISSUE_MESSAGE), so the thread
// is an issue's message conversation: an Agent thread's messages are on no issue.
test("an inbox thread marks an edited message and reads a deleted one as deleted", async () => {
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  const onIssue = { issue_key: "CORE-1", target: null };
  spy("getMessage", {
    message: message("message-1", "Have a look at the build", {
      ...onIssue,
      edited_at: "2026-10-12T00:30:00Z",
    }),
    replies: [
      message("reply-1", "", {
        ...onIssue,
        author: { id: "bob", kind: "user" },
        created_at: "2026-10-12T01:00:00Z",
        deleted_at: "2026-10-12T01:05:00Z",
        deleted_by: { id: "bob", kind: "user" },
        in_reply_to: "message-1",
      }),
    ],
  } satisfies MessageRead);
  renderCard(
    commentRow({ kind: "message", ref: "/issues/CORE-1?message=message-1", thread_id: "message-1" })
  );

  const body = await screen.findByTestId("inbox-thread-message");
  await waitFor(() => expect(body.textContent).toContain("Have a look at the build"));
  const turns = [...body.querySelectorAll("[data-inbox-thread-turn]")];
  expect(turns[0]?.textContent).toContain("edited");
  await waitFor(() => expect(turns[1]?.textContent).toContain("Deleted by"));
});

// A thread box in the Inbox stands for its thread: its reply is the box's own address, which
// nothing ends, so it draws no Cancel reply. Pressed, that control would do nothing and leave the
// draft in the field (MentionComposer's `standing`).
test("an Inbox thread box, comment or Agent, draws no Cancel reply", async () => {
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  serveCommentThread([comment("comment-1", "The retry budget is too small.")]);
  renderCard(commentRow());
  const thread = await screen.findByTestId("inbox-thread-comment");
  await waitFor(() =>
    expect(within(thread).queryAllByRole("form", { name: "Comment composer" }).length).toBe(1)
  );
  expect(within(thread).queryAllByRole("button", { name: "Cancel reply" }).length).toBe(0);
  cleanup();

  listed([session]);
  spy("listAgentMessages", [
    {
      message: message("message-1", "Have a look at the build"),
      replies: [],
    } satisfies MessageRead,
  ]);
  renderCard(plannerAgentRow());
  const agent = await screen.findByTestId("inbox-thread-agent");
  await waitFor(() => expect(agent.querySelector("[data-inbox-agent-composer]")).not.toBeNull());
  expect(within(agent).queryAllByRole("button", { name: "Cancel reply" }).length).toBe(0);
});

// A root its author deleted takes no reply (409 POST_DELETED), so the Inbox thread draws no box
// under it, as the margin's card draws no reply composer there, and offers no Send. A reply the
// reader typed in the box before the delete is not lost: it is drawn as the reader's own words,
// saying the comment was deleted and giving no word of it, with Discard my draft, which drops it.
test("a comment thread whose root is deleted draws no box, and keeps the reply typed there", async () => {
  const user = userEvent.setup();
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  const readThread = serveCommentThread([comment("comment-1", "The retry budget is too small.")]);
  const client = renderCard(commentRow());
  expect(readThread).toHaveBeenCalledWith("comment-1", undefined, expect.any(AbortSignal));
  const thread = await screen.findByTestId("inbox-thread-comment");
  const typed = "Raise it to five.";
  await user.click(await within(thread).findByRole("textbox", { name: "Reply" }));
  await user.paste(typed);

  readThread.mockResolvedValue({
    comment: comment("comment-1", "", {
      deleted_at: "2026-10-12T02:00:00Z",
      deleted_by: { id: "alice", kind: "user" },
    }),
    replies: [],
  });
  await act(() => client.invalidateQueries({ queryKey: ["comment", "comment-1"] }));
  await waitFor(() => expect(thread.textContent).toContain("Deleted by alice"));
  const deleted = {
    box: within(thread).queryByRole("form", { name: "Comment composer" }) !== null,
    lines: within(thread)
      .queryAllByRole("status")
      .map((status) => status.textContent ?? "")
      .filter((text) => text.includes(typed)),
    send: within(thread).queryByRole("button", { name: "Send" }) !== null,
  };
  const discard = within(thread).queryByRole("button", { name: "Discard my draft" });
  if (discard !== null) await user.click(discard);
  expect({ deleted, discarded: thread.textContent?.includes(typed) }).toEqual({
    deleted: {
      box: false,
      lines: [
        `The comment by alice that your reply answered was deleted, so it takes no reply. Your reply is kept here:${typed}`,
      ],
      send: false,
    },
    discarded: false,
  });
});

/** A card for each of `threads`, as the Inbox lists them below 1280 px; the setter draws the list
 *  again with the threads it is handed, over the same client. */
function renderCards(threads: readonly MyReplyRow[]): (threads: readonly MyReplyRow[]) => void {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const tree = (rows: readonly MyReplyRow[]): ReactNode => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        {rows.map((row) => (
          <ThreadRowCard key={row.thread_id} thread={row} />
        ))}
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(threads));
  return (next) => view.rerender(tree(next));
}

/** The card drawing thread `id`. */
function cardOf(id: string): HTMLElement {
  const found = document
    .querySelector(`[data-inbox-thread="${id}"]`)
    ?.closest<HTMLElement>("[data-inbox-thread-card]");
  if (found === null || found === undefined) throw new Error(`no card for ${id}`);
  return found;
}

// Two cards can be two threads of one session, each with a reply box of its own. A reply Dispatch
// refused in one is that thread's: a card for the other thread mounts with none of it - no draft,
// no refusal, no pending turn, no Retry that would send it as a reply there - and the refused
// card's Retry replies under its own thread's newest message.
test("an Agent card shows nothing of a reply refused in another card of its session", async () => {
  listed([session]);
  spy(
    "listAgentMessages",
    ["1", "2"].map(
      (n) =>
        ({
          message: message(`message-${n}`, `Question ${n}`),
          replies: [
            message(`reply-${n}`, `Answer ${n}`, {
              author: { id: "planner", kind: "session" },
              created_at: "2026-10-12T01:00:00Z",
              in_reply_to: `message-${n}`,
            }),
          ],
        }) satisfies MessageRead
    )
  );
  const createAgentMessage = spyOn(api, "createAgentMessage")
    .mockRejectedValueOnce(
      new ApiError(400, { code: "MESSAGE_INPUT", error: "Dispatch refused the message" })
    )
    .mockResolvedValue({} as never);
  restores.push(createAgentMessage);
  const first = plannerAgentRow();
  const second = agentRow("message-2", {
    ...first,
    reply: { ...first.reply, id: "reply-2" },
    thread_id: "message-2",
    unread_reply_ids: ["reply-2"],
  });
  const show = renderCards([first]);
  const user = userEvent.setup();

  await waitFor(() => expect(cardOf("message-1").querySelector("textarea")).not.toBeNull());
  const refusedCard = within(cardOf("message-1"));
  await user.click(refusedCard.getByRole("textbox", { name: "Comment" }));
  await user.paste("Reply meant for the first");
  await user.click(refusedCard.getByRole("button", { name: "Send" }));
  await refusedCard.findByText("Couldn't send — Dispatch refused the message");

  show([first, second]);
  const other = within(cardOf("message-2"));
  expect(other.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" }).value).toBe("");
  expect(other.queryByRole("alert")).toBeNull();
  expect(other.queryByTestId("agent-send-held")).toBeNull();

  await user.click(refusedCard.getByRole("button", { name: "Retry" }));
  await waitFor(() => expect(createAgentMessage).toHaveBeenCalledTimes(2));
  expect(
    createAgentMessage.mock.calls.map(([sessionId, input]) => [sessionId, input.in_reply_to])
  ).toEqual([
    ["planner", "reply-1"],
    ["planner", "reply-1"],
  ]);
});

// Dispatch keeps an Agent row in the Inbox after the person's own reply under it, and marks its
// replies read: the reads around the reply list the row, the write's own read listing it read. The
// row stays in the list, drawn read, and the reading view stays on it, while the write refreshes
// its conversation and the Replies once.
test("an Agent reply on a phone keeps its row, drawn read, and its reading view, and refreshes its conversation and Replies once", async () => {
  const phone = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
    innerWidth: number;
  };
  const oldWidth = phone.innerWidth;
  phone.happyDOM.setViewport({ width: 390 });
  const first = plannerAgentRow();
  const next = agentRow("message-2", {
    ...first,
    reply: { ...first.reply, created_at: "2026-10-12T00:30:00Z", id: "reply-2" },
    thread_id: "message-2",
    unread: false,
    unread_count: 0,
    unread_reply_ids: [],
  });
  let served = [first, next];
  spy("whoAmI", { event_head: "0", kind: "user", login: "alice" });
  spy("getCredentialPending", { pending: [] });
  listed([session]);
  const listAgentMessages = spyOn(api, "listAgentMessages").mockResolvedValue([
    { message: message("message-1", "Question one"), replies: [] },
    { message: message("message-2", "Question two"), replies: [] },
  ]);
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const listMyReplies = spyOn(api, "listMyReplies").mockImplementation(async (input) => ({
    as_of: "2026-10-12T01:00:00Z",
    limit: 200,
    offset: 0,
    rows: input?.state === "inbox" ? served : [],
    total: input?.state === "inbox" ? served.length : 0,
  }));
  const sent = Promise.withResolvers<Message>();
  const createAgentMessage = spyOn(api, "createAgentMessage").mockReturnValue(sent.promise);
  restores.push(getInbox, listAgentMessages, listMyReplies, createAgentMessage);
  const { queryClient, unmount } = renderInbox();
  const invalidate = spyOn(queryClient, "invalidateQueries");
  const user = userEvent.setup();
  const readingRow = () =>
    screen.getByTestId("inbox-reading-view").getAttribute("data-inbox-reading-row");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["agent:message-1", "agent:message-2"]));
    const inboxThreadReads = () =>
      listMyReplies.mock.calls.filter(([input]) => input?.state === "inbox").length;
    expect(inboxThreadReads()).toBe(1);
    await user.click(shortRow("agent:message-1"));
    const view = within(await screen.findByTestId("inbox-reading-view"));
    const box = await view.findByRole("textbox", { name: "Comment" });
    await user.click(box);
    await user.paste("Another thought");
    const send = view.getByRole("button", { name: "Send" });
    await user.click(send);
    await waitFor(() => expect(createAgentMessage).toHaveBeenCalledTimes(1));
    // A live read while the reply is out still lists the row.
    await act(async () =>
      queryClient.invalidateQueries({ queryKey: inboxThreadsQuery().queryKey })
    );
    await waitFor(() => expect(inboxThreadReads()).toBe(2));
    expect(rowIds()).toEqual(["agent:message-1", "agent:message-2"]);
    expect(readingRow()).toBe("agent:message-1");
    expect(send).toHaveFocus();
    expect(send).toHaveAttribute("aria-disabled", "true");
    expect(shortRow("agent:message-1").querySelector('[aria-label="Unread"]')).not.toBeNull();
    served = [{ ...first, unread: false, unread_count: 0, unread_reply_ids: [] }, next];
    await act(async () =>
      sent.resolve(message("own-reply", "Another thought", { in_reply_to: "message-1" }))
    );

    await waitFor(() => expect(inboxThreadReads()).toBe(3)); // The write's own read.
    await waitFor(() => expect(box).toHaveValue(""));
    expect(readingRow()).toBe("agent:message-1");
    expect(screen.queryByText("This item left your Inbox.")).not.toBeInTheDocument();
    expect(rowIds()).toEqual(["agent:message-1", "agent:message-2"]);
    expect(shortRow("agent:message-1").querySelector('[aria-label="Unread"]')).toBeNull();
    expect(getInbox).toHaveBeenCalledTimes(1);
    expect(
      invalidate.mock.calls.filter(
        ([filters]) =>
          JSON.stringify(filters?.queryKey) ===
          JSON.stringify(agentMessagesQuery(session.session_id).queryKey)
      )
    ).toHaveLength(1);
    expect(createAgentMessage).toHaveBeenCalledTimes(1);
  } finally {
    invalidate.mockRestore();
    unmount();
    phone.happyDOM.setViewport({ width: oldWidth });
  }
});

// An Agent card's box replies under its thread's newest message, which no press of the reader's
// moves. A message that comes while the box holds a refused reply moves the box onto it, so the
// refusal has no Retry there, and the box says what it can do: Discard, to write a reply to the
// newer message - never "reply to that message again", which it offers no way to do.
test("an Agent card whose thread moves on under a refused reply says what its box can do", async () => {
  listed([session]);
  const answer = (id: string, body: string, at: string) =>
    message(id, body, {
      author: { id: "planner", kind: "session" },
      created_at: at,
      in_reply_to: "message-1",
    });
  const thread = (replies: Message[]): MessageRead[] => [
    { message: message("message-1", "Have a look at the build"), replies },
  ];
  const first = answer("reply-1", "Looked at it.", "2026-10-12T01:00:00Z");
  const list = spyOn(api, "listAgentMessages").mockResolvedValue(thread([first]));
  restores.push(list);
  const createAgentMessage = spyOn(api, "createAgentMessage").mockRejectedValue(
    new ApiError(400, { code: "MESSAGE_INPUT", error: "Dispatch refused the message" })
  );
  restores.push(createAgentMessage);
  const client = renderCard(plannerAgentRow());
  const user = userEvent.setup();

  await user.click(await screen.findByRole("textbox", { name: "Comment" }));
  await user.paste("Reply to the first answer");
  await user.click(screen.getByRole("button", { name: "Send" }));
  await screen.findByText("Couldn't send — Dispatch refused the message");

  list.mockResolvedValue(
    thread([first, answer("reply-2", "And one more thing.", "2026-10-12T02:00:00Z")])
  );
  await act(() => client.invalidateQueries());
  expect(
    await screen.findByText(
      "This message was written as a reply to an earlier message, and this box now replies to a newer one. Discard it to write a reply here."
    )
  ).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
  expect(screen.getByRole("button", { name: "Discard draft" })).toBeTruthy();
  expect(createAgentMessage).toHaveBeenCalledTimes(1);
});

test("a selection in an Agent card's turns offers Quote reply and q puts it in the composer", async () => {
  listed([session]);
  spy("listAgentMessages", [
    {
      message: message("message-1", "Which checks have you read?"),
      replies: [
        message("reply-1", "Both hold: the mirror keeps **one lease per shard**.", {
          author: { id: "planner", kind: "session" },
          created_at: "2026-10-12T01:00:00Z",
          in_reply_to: "message-1",
        }),
      ],
    } satisfies MessageRead,
  ]);
  const user = userEvent.setup();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });

  function InboxHost(): ReactNode {
    useKeymapScope("inbox");
    useSelectionBarKeys("inbox");
    return (
      <>
        <ThreadRowCard thread={plannerAgentRow()} />
        <SelectedWordsBar />
      </>
    );
  }

  render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <InboxHost />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  const composer = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
  const threadBody = await screen.findByTestId("inbox-thread-agent");
  const replyTurn = threadBody.querySelector(
    '[data-inbox-thread-turn="reply-1"] .dispatch-markdown'
  );
  if (replyTurn === null) throw new Error("reply turn not drawn");
  const range = document.createRange();
  range.selectNodeContents(replyTurn);
  const selection = window.getSelection();
  selection?.removeAllRanges();
  selection?.addRange(range);
  act(() => {
    document.dispatchEvent(new Event("selectionchange"));
  });

  const bar = await screen.findByRole("toolbar", { name: "Selected words" });
  expect(within(bar).getByRole("button", { name: /Quote reply/ })).toBeTruthy();

  await user.keyboard("q");
  await waitFor(() =>
    expect(composer.value).toBe("> Both hold: the mirror keeps **one lease per shard**.\n\n")
  );
  expect(document.activeElement).toBe(composer);
});

test("an Inbox comment item reads its own thread, not the issue's comments", async () => {
  const root = comment("comment-1", "Only this discussion.");
  const reply = comment("comment-2", "A reply in this discussion.", {
    created_at: "2026-10-12T01:00:00Z",
    reply_to: root.id,
  });
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  const wide = spyOn(api, "listComments").mockResolvedValue([root, reply]);
  const thread = spyOn(api, "getComment").mockResolvedValue({ comment: root, replies: [reply] });
  restores.push(wide, thread);
  renderCard(commentRow());
  expect(await screen.findByText(reply.body)).toBeTruthy();
  expect(wide).not.toHaveBeenCalled();
  expect(thread.mock.calls[0]?.[0]).toBe(root.id);
});

test("the last Inbox observer leaving a pending comment thread aborts its read", async () => {
  const started = Promise.withResolvers<AbortSignal | undefined>();
  const pending = Promise.withResolvers<{ comment: Comment; replies: Comment[] }>();
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  restores.push(
    spyOn(api, "getComment").mockImplementation((_id, _press, signal) => {
      started.resolve(signal);
      return pending.promise;
    })
  );
  try {
    const client = renderCard(commentRow());
    const second = new QueryObserver(client, {
      queryKey: ["comment", "comment-1"],
      queryFn: ({ signal }) => api.getComment("comment-1", undefined, signal),
    });
    const stop = second.subscribe(() => {});
    let signal: AbortSignal | undefined;
    try {
      await act(async () => {
        signal = await started.promise;
      });
      expect(signal).toBeInstanceOf(AbortSignal);
      cleanup();
      expect(signal?.aborted).toBe(false);
    } finally {
      stop();
    }
    expect(signal?.aborted).toBe(true);
  } finally {
    await act(async () =>
      pending.resolve({ comment: comment("comment-1", "Question"), replies: [] })
    );
  }
});

test("opening earlier Inbox replies updates the button before drawing the replies", async () => {
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  serveCommentThread([
    comment("comment-1", "The question."),
    comment("comment-2", "Earlier answer.", {
      created_at: "2026-10-12T00:15:00Z",
      reply_to: "comment-1",
    }),
    comment("comment-middle", "Middle answer.", {
      created_at: "2026-10-12T00:45:00Z",
      reply_to: "comment-1",
    }),
    comment("comment-3", "Newest answer.", {
      created_at: "2026-10-12T01:00:00Z",
      reply_to: "comment-1",
    }),
  ]);
  renderCard(commentRow());
  const disclosure = await screen.findByRole("button", { name: "Show 1 earlier reply" });
  const releaseFrame = holdFrames();
  try {
    act(() => {
      disclosure.focus();
      disclosure.click();
    });
    expect(disclosure).toHaveAttribute("aria-expanded", "true");
    expect(disclosure).toHaveFocus();
    expect(screen.queryByText("Earlier answer.")).toBeNull();
    expect(screen.getByText("Newest answer.")).toBeTruthy();
  } finally {
    await releaseFrame();
  }
  expect(await screen.findByText("Earlier answer.")).toBeTruthy();
  expect(disclosure).toHaveFocus();
});

// The reading pane's thread opens at its first unread reply under Oldest first. An order picked
// while it is open reorders it where it stands: the pick back to Oldest first does not scroll to
// that reply again.
test("ThreadBody keeps its place for an order given after it opened", async () => {
  const user = userEvent.setup();
  spy("getIssue", { closed_at: null } as unknown as IssueDetails);
  const reply = (id: string, body: string, hour: number) =>
    comment(id, body, {
      author: { id: "bob", kind: "user" },
      created_at: `2026-10-12T0${hour}:00:00Z`,
      reply_to: "comment-1",
    });
  serveCommentThread([
    comment("comment-1", "The retry budget is too small."),
    reply("comment-2", "First reply.", 1),
    reply("comment-3", "Second reply.", 2),
    reply("comment-4", "Third reply.", 3),
    reply("comment-5", "Fourth reply.", 4),
  ]);
  // The thread's open is written through `placeInView` (`features/doc/readers-place.ts`), which
  // measures the column and moves it rather than calling `scrollIntoView`. So the column is laid
  // out with its first unread turn `UNREAD_BELOW` down it, and where the column stands says
  // where the page put the reader.
  const column = readingColumn();
  restores.push(
    spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) {
      if (this === column) {
        return {
          bottom: COLUMN_TOP + COLUMN_HEIGHT,
          height: COLUMN_HEIGHT,
          top: COLUMN_TOP,
        } as DOMRect;
      }
      const holdsUnread = this.querySelector("[data-inbox-thread-first-unread]") !== null;
      const top = COLUMN_TOP + (holdsUnread ? UNREAD_BELOW : 0) - column.scrollTop;
      return { bottom: top + 100, height: 100, top } as DOMRect;
    })
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  try {
    render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <OrderPicker />
          <ThreadBody
            openAtFirstUnread
            thread={commentRow({
              // Read through the second reply, so the third and the fourth are unread.
              read_through: "2026-10-12T02:30:00Z",
              reply: {
                author: { id: "bob", kind: "user" },
                created_at: "2026-10-12T04:00:00Z",
                first_line: "Fourth reply.",
                id: "comment-5",
                kind: "reply",
              },
              unread_count: 2,
            })}
          />
        </QueryClientProvider>
      </MemoryRouter>,
      { container: column }
    );
    const body = await screen.findByTestId("inbox-thread-comment");
    const turns = () =>
      [...body.querySelectorAll("[data-inbox-thread-turn]")].map((turn) =>
        turn.getAttribute("data-inbox-thread-turn")
      );

    // Oldest first when it opened: the two read replies folded, and the first unread one brought
    // to the column's top.
    await waitFor(() => expect(turns()).toEqual(["comment-1", "comment-4", "comment-5"]));
    await waitFor(() => expect(column.scrollTop).toBe(UNREAD_BELOW));
    expect(
      body.querySelector("[data-inbox-thread-first-unread]")?.getAttribute("data-inbox-thread-turn")
    ).toBe("comment-4");

    // The reader scrolls back up to the thread's root, and then picks an order twice.
    column.scrollTop = 0;
    await user.click(screen.getByRole("button", { name: "Newest first" }));
    expect(turns()).toEqual(["comment-1", "comment-5", "comment-4"]);
    await user.click(screen.getByRole("button", { name: "Oldest first" }));
    expect(turns()).toEqual(["comment-1", "comment-4", "comment-5"]);
    // Both orders came after the thread opened, and neither scrolled it: the column stands where
    // the reader left it.
    expect(column.scrollTop).toBe(0);

    await user.click(screen.getByRole("button", { name: "Show 2 earlier replies" }));
    await waitFor(() =>
      expect(turns()).toEqual(["comment-1", "comment-2", "comment-3", "comment-4", "comment-5"])
    );
    await user.click(screen.getByRole("button", { name: "Newest first" }));
    expect(screen.getByRole("button", { name: "Show fewer replies" })).toBeTruthy();
    expect(turns()).toEqual(["comment-1", "comment-5", "comment-4", "comment-3", "comment-2"]);
  } finally {
    cleanup();
    column.remove();
  }
});

for (const host of ["issue", "document", "unresolved document"] as const) {
  test(`a ${host} comment thread reads only its focused comment`, async () => {
    const root = comment("comment-1", "Only this thread");
    const focused = spyOn(api, "getComment").mockResolvedValue({ comment: root, replies: [] });
    const issueList = spyOn(api, "listComments").mockResolvedValue([]);
    const documentList = spyOn(api, "listArtifactComments").mockResolvedValue([]);
    restores.push(focused, issueList, documentList);
    spy("getIssue", { closed_at: null });
    if (host === "unresolved document") {
      restores.push(
        spyOn(api, "getProjectArtifact").mockReturnValue(Promise.withResolvers<never>().promise)
      );
    }
    const document = { name: "Runbook", project: "CORE", slug: "runbook" };
    renderCard(
      commentRow(
        host === "issue"
          ? {}
          : {
              document,
              issue: undefined,
              ...(host === "document"
                ? {
                    anchor: {
                      artifact_id: "artifact-1",
                      block_id: "b1",
                      mark_id: "mark-1",
                      orphaned: false,
                      quote: "Passage",
                      version: 1,
                    },
                  }
                : {}),
            }
      )
    );
    expect(focused).toHaveBeenCalledWith("comment-1", undefined, expect.any(AbortSignal));
    await screen.findByText("Only this thread");
    expect(issueList).not.toHaveBeenCalled();
    expect(documentList).not.toHaveBeenCalled();
  });
}

test("a legacy reply row draws its focused subtree in route order without its ancestor", async () => {
  const ancestor = comment("A", "Ancestor");
  const selected = comment("B", "Selected reply", { reply_to: "A" });
  const later = comment("D", "First from route", { answers: "C", reply_to: "A" });
  const earlier = comment("C", "Second from route", { reply_to: "B" });
  spy("getIssue", { closed_at: null });
  const focused = spy("getComment", { comment: selected, replies: [later, earlier] });
  spy("listComments", [ancestor, selected, later, earlier]);
  renderCard(commentRow({ thread_id: "B" }));
  expect(focused).toHaveBeenCalledWith("B", undefined, expect.any(AbortSignal));
  await screen.findByText("Selected reply");
  const body = screen.getByTestId("inbox-thread-comment");
  expect(
    [...body.querySelectorAll("[data-inbox-thread-turn]")].map((turn) =>
      turn.getAttribute("data-inbox-thread-turn")
    )
  ).toEqual(["B", "D", "C"]);
  expect(body.textContent).not.toContain("Ancestor");
});

test("a focused comment answer keeps each reader's excerpts separate from reused owner caches", async () => {
  const root = comment("comment-1", "Focused root");
  const reply = comment("comment-2", "Focused reply", { reply_to: root.id });
  const block = {
    block_id: "b1",
    node: "comment/comment-1#b1",
    removed: false,
    text: "Every reader's shared excerpt",
  };
  const ownerList = [root, { ...reply, reply_block: block }];
  const clients: QueryClient[] = [];
  spy("getIssue", { closed_at: null });
  spy("listAgents", []);
  spy("listMyReplies", {
    as_of: "2026-12-01T00:00:00Z",
    limit: 200,
    offset: 0,
    rows: [],
    total: 0,
  });
  for (const login of ["alice", "bob"]) {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    clients.push(client);
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login });
    client.setQueryData(["comments", "CORE-1"], ownerList);
    const response = Promise.withResolvers<Response>();
    const requests: string[] = [];
    const transport = spyOn(globalThis, "fetch").mockImplementation((async (
      input: RequestInfo | URL
    ) => {
      requests.push(String(input));
      return (await response.promise).clone();
    }) as typeof fetch);
    restores.push(transport);
    renderCard(commentRow(), client);
    expect(client.getQueryData(["comment", root.id])).toBeUndefined();
    expect(screen.queryByText("Focused root")).toBeNull();
    await act(async () => {
      response.resolve(
        Response.json({
          comment: root,
          replies: [
            { ...reply, reply_block: { ...block, text: `${login}'s acting-reader excerpt` } },
          ],
        })
      );
      await response.promise;
    });
    expect(requests).toEqual(["/api/v1/comments/comment-1"]);
    expect(client.getQueryState(["comment", root.id])?.error).toBeNull();
    await screen.findByText("Focused reply");
    expect(requests).toEqual(["/api/v1/comments/comment-1"]);
    expect(
      client.getQueryData<CommentRead>(["comment", root.id])?.replies?.[0]?.reply_block?.text
    ).toBe(`${login}'s acting-reader excerpt`);
    expect(client.getQueryData<typeof ownerList>(["comments", "CORE-1"])).toEqual(ownerList);
    cleanup();
    renderCard(commentRow(), client);
    await screen.findByText("Focused reply");
    expect(requests).toEqual(["/api/v1/comments/comment-1"]);
    cleanup();
    transport.mockRestore();
  }
  expect(
    clients.map(
      (client) =>
        client.getQueryData<CommentRead>(["comment", root.id])?.replies?.[0]?.reply_block?.text
    )
  ).toEqual(["alice's acting-reader excerpt", "bob's acting-reader excerpt"]);
});

test("an issue message thread reads only its focused message", async () => {
  const root = message("message-1", "Focused message", { issue_key: "CORE-1", target: null });
  const focused = spyOn(api, "getMessage").mockResolvedValue({ message: root, replies: [] });
  const list = spyOn(api, "listIssueMessages").mockResolvedValue([]);
  restores.push(focused, list);
  spy("getIssue", { closed_at: null });
  renderCard(commentRow({ kind: "message", thread_id: root.id }));
  expect(focused).toHaveBeenCalledWith("CORE-1", "message-1", undefined, expect.any(AbortSignal));
  await screen.findByText("Focused message");
  expect(list).not.toHaveBeenCalled();
});

/** The hashes of the queries whose fetches begin on `client` from now, in the order they begin. */
function fetchesBegun(client: QueryClient): {
  readonly hashes: string[];
  readonly stop: () => void;
} {
  const hashes: string[] = [];
  const stop = client.getQueryCache().subscribe((event) => {
    if (event.type === "updated" && event.action.type === "fetch") {
      hashes.push(event.query.queryHash);
    }
  });
  return { hashes, stop };
}

/** The two refreshes a live page makes: an event's, through its targets, and the whole cache's,
 *  after an incomplete replay. */
const REFRESHES = ["an event's", "the whole-cache"] as const;

const INBOX_LIST = inboxThreadsQuery().queryKey;
const ISSUE_THREADS = ["me", "replies", { issue: "CORE-1" }];
const ISSUE = ["issue", "CORE-1"];
const WHOAMI = ["whoami"];
const AGENT_LIST = agentMessagesQuery("planner").queryKey;
const AGENT_ROOT = agentConversationQuery("planner", "message-1").queryKey;
const AGENT_STATES = [userAgentStateQuery().queryKey, ["agent-states", ["session:planner"]]];

/** Each kind of thread whose body reports its own reads: the reads of it a refresh starts, the
 *  row and answers it opens on, an event that refreshes it and the reader's Inbox list, every
 *  other read each refresh starts, and the read each refresh's own order reaches first. */
const OWN_READS = [
  {
    event: {
      issue_key: "CORE-1",
      payload: { id: "message-1", thread_logins: ["alice"] },
      type: "message.edited",
    },
    first: { "an event's": ISSUE, "the whole-cache": INBOX_LIST },
    keys: [["issue-message", "CORE-1", "message-1"]],
    kind: "issue message",
    open: (): MyReplyRow => {
      spy("getMessage", {
        message: message("message-1", "Words before the event", {
          issue_key: "CORE-1",
          target: null,
        }),
        replies: [],
      });
      spy("getIssue", { closed_at: null });
      return commentRow({ kind: "message", thread_id: "message-1" });
    },
    reads: {
      "an event's": [ISSUE, INBOX_LIST, ISSUE_THREADS],
      "the whole-cache": [ISSUE, INBOX_LIST, ISSUE_THREADS, WHOAMI],
    },
  },
  {
    event: {
      issue_key: "CORE-1",
      payload: { id: "comment-1", thread_logins: ["alice"] },
      type: "comment.edited",
    },
    first: { "an event's": ISSUE, "the whole-cache": INBOX_LIST },
    keys: [["comment", "comment-1"]],
    kind: "comment",
    open: (): MyReplyRow => {
      spy("getComment", { comment: comment("comment-1", "Words before the event"), replies: [] });
      spy("getIssue", { closed_at: null });
      return commentRow();
    },
    reads: {
      "an event's": [ISSUE, INBOX_LIST, ISSUE_THREADS],
      "the whole-cache": [ISSUE, INBOX_LIST, ISSUE_THREADS, WHOAMI],
    },
  },
  {
    event: {
      issue_key: null,
      payload: {
        id: "reply-2",
        in_reply_to: "message-1",
        target: "session:planner",
        thread_logins: ["alice"],
      },
      type: "message.created",
    },
    first: { "an event's": AGENT_LIST, "the whole-cache": INBOX_LIST },
    keys: [AGENT_LIST],
    kind: "Agent",
    open: (): MyReplyRow => {
      listed([session]);
      spy("listAgentMessages", listedOnce("Words before the event"));
      return plannerAgentRow({ unread_reply_ids: [] });
    },
    reads: {
      "an event's": [INBOX_LIST],
      "the whole-cache": [INBOX_LIST, WHOAMI, ...AGENT_STATES],
    },
  },
  {
    event: {
      issue_key: null,
      payload: {
        id: "reply-2",
        in_reply_to: "message-1",
        target: "session:planner",
        thread_logins: ["alice"],
      },
      type: "message.created",
    },
    first: { "an event's": AGENT_LIST, "the whole-cache": INBOX_LIST },
    keys: [AGENT_LIST, AGENT_ROOT],
    kind: "Agent read by its root",
    open: (): MyReplyRow => {
      listed([session]);
      spy("listAgentMessages", []).mockImplementation(async (_session, _press, root) =>
        root === undefined ? [] : listedOnce("Words before the event")
      );
      return plannerAgentRow({ unread_reply_ids: [] });
    },
    reads: {
      "an event's": [INBOX_LIST],
      "the whole-cache": [INBOX_LIST, WHOAMI, ...AGENT_STATES],
    },
  },
] as const;

// A refresh sends first the reads a component reports on screen (`refreshQueries`), and the rest in
// the order it reached them: the event's targets, or for the whole cache the order the queries were
// made, the Inbox list's before the thread's. An Inbox list answer that lands before the open
// thread's renders every row in one pass, and the thread's new words wait behind it, so the open
// thread reports its own reads and the refresh asks them first. The report orders the reads and
// holds none back: off the screen the same reads go, in the order the refresh reached them.
for (const own of OWN_READS) {
  for (const refreshed of REFRESHES) {
    test(`${refreshed} refresh reads an open ${own.kind} thread first, and the same reads off the screen`, async () => {
      const intersections = installIntersectionObserver();
      spy("listMyReplies", {
        as_of: "2026-10-12T00:00:00Z",
        limit: 200,
        offset: 0,
        rows: [],
        total: 0,
      });
      // Every read here answers, as on the page: a read that failed is read again after the
      // interval, which would hold it out of the next refresh's reads.
      spy("whoAmI", { event_head: "0", kind: "user", login: "alice" });
      const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      const inbox = new QueryObserver(client, inboxThreadsQuery()).subscribe(() => {});
      const row = own.open();
      renderCard(row, client);
      const begun = fetchesBegun(client);
      const event = {
        actor: { id: "bob", kind: "user" },
        created_at: "2026-10-12T01:00:06Z",
        id: 1,
        notify: false,
        seq: 1,
        ...own.event,
      } as unknown as DispatchEvent;
      const refresh = async (): Promise<string[]> => {
        begun.hashes.splice(0);
        let started: string[] = [];
        await act(async () => {
          refreshQueries(
            client,
            refreshed === "an event's" ? eventRefreshTargets(event, "alice") : undefined
          );
          started = [...begun.hashes];
          await settle();
        });
        return started;
      };
      const ownReads = own.keys.map((key) => hashKey(key));
      const screenStates = () => ownReads.map((hash) => queryScreenState(client, hash));
      try {
        await screen.findByText("Words before the event");
        const body = screen.getByTestId(`inbox-thread-${row.kind}`);
        expect(intersections.observed()).toContain(body);
        await onFakeClock(async () => {
          await jump(MIN_REFETCH_INTERVAL_MS);
          expect(screenStates()).toEqual(ownReads.map(() => "on"));
          const shown = await refresh();
          await jump(MIN_REFETCH_INTERVAL_MS);
          act(() => intersections.hide(body));
          expect(screenStates()).toEqual(ownReads.map(() => "off"));
          const hidden = await refresh();

          const reads = [...ownReads, ...own.reads[refreshed].map((key) => hashKey(key))].sort();
          expect([...shown].sort()).toEqual(reads);
          expect([...hidden].sort()).toEqual(reads);
          expect([...shown.slice(0, ownReads.length)].sort()).toEqual([...ownReads].sort());
          expect(hidden[0]).toBe(hashKey(own.first[refreshed]));
        });
      } finally {
        inbox();
        begun.stop();
        intersections.restore();
      }
    });
  }
}

for (const own of OWN_READS.filter(({ kind }) => kind === "issue message" || kind === "comment")) {
  test(`an event's refresh reads an open ${own.kind} thread before its issue and the Inbox list`, async () => {
    // An observer that reports nothing: the thread stands on screen, as it does on the page until
    // the browser's first report.
    const intersections = installIntersectionObserver();
    spy("listMyReplies", {
      as_of: "2026-10-12T00:00:00Z",
      limit: 200,
      offset: 0,
      rows: [],
      total: 0,
    });
    spy("whoAmI", { event_head: "0", kind: "user", login: "alice" });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const inbox = new QueryObserver(client, inboxThreadsQuery()).subscribe(() => {});
    renderCard(own.open(), client);
    const begun = fetchesBegun(client);
    const event = {
      actor: { id: "bob", kind: "user" },
      created_at: "2026-10-12T01:00:06Z",
      id: 1,
      notify: false,
      seq: 1,
      ...own.event,
    } as unknown as DispatchEvent;
    try {
      await screen.findByText("Words before the event");
      await onFakeClock(async () => {
        await jump(MIN_REFETCH_INTERVAL_MS);
        begun.hashes.splice(0);
        await act(async () => {
          refreshQueries(client, eventRefreshTargets(event, "alice"));
          await settle();
        });
      });
      expect(begun.hashes[0]).toBe(hashKey(own.keys[0]));
    } finally {
      inbox();
      begun.stop();
      intersections.restore();
    }
  });
}

test("a focused thread draws before its issue read answers", async () => {
  const issue = Promise.withResolvers<IssueDetails>();
  restores.push(spyOn(api, "getIssue").mockReturnValue(issue.promise));
  const focused = spy("getComment", {
    comment: comment("comment-1", "Ready before the issue"),
    replies: [],
  });
  spy("listComments", []);
  renderCard(commentRow());
  expect(focused).toHaveBeenCalledWith("comment-1", undefined, expect.any(AbortSignal));
  await screen.findByText("Ready before the issue");
  await act(async () => {
    issue.resolve({ closed_at: "2026-12-01T00:00:00Z" } as IssueDetails);
    await issue.promise;
  });
});

test("an unanchored document thread disappears when its document read fails", async () => {
  const document = Promise.withResolvers<never>();
  restores.push(spyOn(api, "getProjectArtifact").mockReturnValue(document.promise));
  spy("getComment", { comment: comment("comment-1", "Early thread"), replies: [] });
  renderCard(
    commentRow({
      document: { name: "Runbook", project: "CORE", slug: "runbook" },
      issue: undefined,
    })
  );
  await screen.findByText("Early thread");
  await act(async () => {
    document.reject(new ApiError(404, { code: "NOT_FOUND", error: "document not found" }));
    await document.promise.catch(() => {});
  });
  await waitFor(() => expect(screen.getByTestId("inbox-thread-comment").textContent).toBe(""));
});

test("an unanchored document thread draws its reply box with its turns, before its document read answers", async () => {
  const document = Promise.withResolvers<never>();
  restores.push(spyOn(api, "getProjectArtifact").mockReturnValue(document.promise));
  spy("getComment", {
    comment: comment("comment-1", "Early thread", {
      artifact_id: "artifact-1",
      issue_key: null,
    }),
    replies: [],
  });
  renderCard(
    commentRow({
      document: { name: "Runbook", project: "CORE", slug: "runbook" },
      issue: undefined,
    })
  );
  await screen.findByText("Early thread");
  expect(screen.getByRole("textbox", { name: "Reply" })).toHaveValue("");
  expect(screen.getByRole("button", { name: "Send" })).toHaveAttribute("aria-disabled", "true");
});

// While the Inbox's selected thread opens, a block of it can still settle: a reply still parsing,
// a diagram still to be drawn. What the thread draws after such a block is shown as it is drawn:
// the read mark reads where the reader's eyes can be, so a reply it marks read is one the reader
// could see, and what the reader has seen stays shown through an order or a live change.

/** When thread `comment-1`'s root was written, which is where its read mark stands here, so every
 *  reply is unread and none is folded away. */
const ROOT_AT = "2026-10-12T00:00:00Z";

/** A reply of bob's to `comment-1`, `minutes` after its root. */
function bobsReply(id: string, body: string, minutes: number): Comment {
  return comment(id, body, {
    author: { id: "bob", kind: "user" },
    created_at: new Date(Date.parse(ROOT_AT) + minutes * 60_000).toISOString(),
    reply_to: "comment-1",
  });
}

/** A reply of the planner session's to `message-1`, `minutes` after it. */
function plannersReply(id: string, body: string, minutes: number): Message {
  return message(id, body, {
    author: { id: "planner", kind: "session" },
    created_at: new Date(Date.parse(ROOT_AT) + minutes * 60_000).toISOString(),
    in_reply_to: "message-1",
  });
}

/** A body longer than `markdownWorkerThreshold` with no stored tree, which the parse worker holds
 *  until a row lets it answer. */
const PARSED_LATE = "A long answer. ".repeat(200);
/** A body that is one diagram, which happy-dom draws without a layout. */
const DIAGRAM = "```mermaid\nsequenceDiagram\n  Alice->>Bob: Hi\n```";

/** Each element of `element`, itself included, whose computed visibility is hidden, by its tag and
 *  its first words: what of it the reader cannot see. happy-dom keeps each element's computed
 *  style, the visibility it inherits included, until a style sheet changes, so the sheets are
 *  handed back first and a style written on an element above it is read afresh. */
function hiddenParts(element: Element | null | undefined): string[] {
  if (element == null) throw new Error("cannot decide: the element is not drawn");
  document.adoptedStyleSheets = [...document.adoptedStyleSheets];
  return [element, ...element.querySelectorAll("*")]
    .filter((part) => getComputedStyle(part).visibility === "hidden")
    .map((part) => `${part.localName}: ${(part.textContent ?? "").slice(0, 40)}`);
}

/** The reader's dwell on `turn`, the thread's newest message, whose read mark watches the element
 *  around it (`useDwell`). */
async function dwellOnNewest(
  intersections: IntersectionControl,
  turn: Element | null
): Promise<void> {
  const watched = turn?.parentElement;
  if (watched == null) throw new Error("cannot decide: the newest message is not drawn");
  await waitFor(() =>
    expect(intersections.observed().includes(watched), "the read mark watches it").toBe(true)
  );
  await onFakeClock(() => dwellOn(intersections, watched));
}

/** Thread `comment-1`, its root and `replies` drawn as the Inbox's selected result, read through
 *  `readThrough`, in `container` where one is given. Its read has answered before it draws, and the
 *  reader's unread set holds it, so its read mark watches its newest reply. `kept` is a reply the
 *  reader typed in its box before it opened, and never sent. */
function openSelectedThread(
  root: Comment,
  replies: readonly Comment[],
  {
    container,
    kept,
    readThrough = ROOT_AT,
  }: { container?: HTMLElement; kept?: string; readThrough?: string } = {}
) {
  const client = new QueryClient(NO_RETRY);
  seedUnread(client, { issue: "CORE-1" }, ["comment-1"]);
  if (kept !== undefined) {
    unsentDraftsOf(signedInAsReader(client)).write(composerNameOf(threadSendKey("comment-1")), {
      body: kept,
      replacement: "",
    });
  }
  client.setQueryData(issueQuery("CORE-1").queryKey, {
    closed_at: null,
  } as unknown as IssueDetails);
  client.setQueryData(["comment", "comment-1"], { comment: root, replies });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <InboxOpenPaintScope threadId="comment-1">
          <ThreadBody thread={commentRow({ read_through: readThrough })} />
        </InboxOpenPaintScope>
      </QueryClientProvider>
    </MemoryRouter>,
    container === undefined ? undefined : { container }
  );
  return {
    client,
    composer: () => view.container.querySelector("textarea"),
    turn: (id: string) => view.container.querySelector(`[data-inbox-thread-turn="${id}"]`),
    view,
  };
}

/** Conversation `message-1` with the planner session, `replies` under it, drawn as the Inbox's
 *  selected result with `unread` its unread replies, in `container` where one is given. Its read
 *  has answered before it draws, and the reader's state counts those replies unread, so its read
 *  mark watches its newest reply. */
function openSelectedConversation(
  replies: readonly Message[],
  unread: readonly string[],
  container?: HTMLElement
) {
  listed([session]);
  const client = new QueryClient(NO_RETRY);
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(userAgentStateQuery().queryKey, {
    planner: { unread_replies: unread.length },
  });
  client.setQueryData(agentMessagesQuery("planner").queryKey, [
    {
      message: message("message-1", "Have a look at the build"),
      replies: [...replies],
    } satisfies MessageRead,
  ]);
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <InboxOpenPaintScope threadId="message-1">
          <ThreadBody thread={plannerAgentRow({ unread_reply_ids: [...unread] })} />
        </InboxOpenPaintScope>
      </QueryClientProvider>
    </MemoryRouter>,
    container === undefined ? undefined : { container }
  );
  return {
    client,
    turn: (id: string) => view.container.querySelector(`[data-inbox-thread-turn="${id}"]`),
    view,
  };
}

/** The selected thread opened with bob's long reply still parsing and a short reply under it, and
 *  that long reply's body. */
async function openUnderAReplyStillParsing(worker: InstalledParseWorker) {
  const opened = openSelectedThread(comment("comment-1", "The plan."), [
    bobsReply("comment-2", PARSED_LATE, 1),
    bobsReply("comment-3", "The reply under the long one.", 2),
  ]);
  await act(() => worker.waitForRequests(1));
  const parsing = opened.turn("comment-2")?.querySelector("[data-markdown-pending]") ?? null;
  expect(parsing, "cannot decide: the long reply is not parsing").not.toBeNull();
  return { ...opened, parsing };
}

test("an opening thread marks its newest reply read under a reply still parsing only while the reader can see all of it", async () => {
  const intersections = installIntersectionObserver();
  const worker = installFakeParseWorker();
  try {
    const opened = await openUnderAReplyStillParsing(worker);
    const atMark: { hidden: string[]; parsing: boolean }[] = [];
    const mark = answerThreadReads().mockImplementation(async () => {
      atMark.push({
        hidden: hiddenParts(opened.turn("comment-3")),
        parsing: opened.parsing?.hasAttribute("data-markdown-pending") === true,
      });
    });
    await dwellOnNewest(intersections, opened.turn("comment-3"));
    expect(mark.mock.calls.map(([thread, body]) => [thread, body])).toEqual([
      ["comment-1", { read_through: "2026-10-12T01:00:00Z" }],
    ]);
    expect(atMark).toEqual([{ hidden: [], parsing: true }]);
  } finally {
    cleanup();
    intersections.restore();
    restoreParseWorker();
  }
});

/** The add-on worker in place of the page's, its diagrams held for the whole row, and the
 *  registry's read held until the row restores them. */
function holdDiagramsAndNames() {
  const { states } = heldStates([session]);
  const pageWorker = globalThis.Worker;
  globalThis.Worker = AddOnWorker as unknown as typeof Worker;
  addOnAnswers.drawings = new Promise<void>(() => {});
  resetMermaidDiagrams();
  return {
    async restore() {
      await act(async () => states.resolve());
      resetMermaidDiagrams();
      addOnAnswers.drawings = Promise.resolve();
      globalThis.Worker = pageWorker;
    },
  };
}

// A byline the registry has still to name keeps the thread opening, and a diagram in the newest
// reply still draws: the words after the diagram are the reply's too.
test("an opening thread marks its newest reply read only while the reader can see the words after a diagram still drawing in it", async () => {
  const intersections = installIntersectionObserver();
  const held = holdDiagramsAndNames();
  try {
    const opened = openSelectedThread(
      comment("comment-1", "The plan.", { author: REPLYING_SESSION }),
      [bobsReply("comment-2", `${DIAGRAM}\n\nThe words after the diagram.`, 1)]
    );
    await act(async () => {});
    const diagram =
      opened.turn("comment-2")?.querySelector(`[${MERMAID_PENDING_ATTRIBUTE}]`) ?? null;
    expect(diagram, "cannot decide: the diagram is not waiting for its drawing").not.toBeNull();
    const atMark: { drawing: boolean; hidden: string[] }[] = [];
    const mark = answerThreadReads().mockImplementation(async () => {
      atMark.push({
        drawing: diagram?.hasAttribute(MERMAID_PENDING_ATTRIBUTE) === true,
        hidden: hiddenParts(opened.turn("comment-2")),
      });
    });
    await dwellOnNewest(intersections, opened.turn("comment-2"));
    expect(mark.mock.calls.map(([thread, body]) => [thread, body])).toEqual([
      ["comment-1", { read_through: "2026-10-12T01:00:00Z" }],
    ]);
    expect(atMark).toEqual([{ drawing: true, hidden: [] }]);
  } finally {
    cleanup();
    intersections.restore();
    await held.restore();
  }
});

test("an opening Agent conversation marks its newest reply read under a reply still parsing only while the reader can see all of it", async () => {
  const intersections = installIntersectionObserver();
  const worker = installFakeParseWorker();
  try {
    const opened = openSelectedConversation(
      [plannersReply("reply-1", PARSED_LATE, 1), plannersReply("reply-2", "Looked at it.", 2)],
      ["reply-1", "reply-2"]
    );
    await act(() => worker.waitForRequests(1));
    const parsing = opened.turn("reply-1")?.querySelector("[data-markdown-pending]") ?? null;
    expect(parsing, "cannot decide: the long reply is not parsing").not.toBeNull();
    const atMark: { hidden: string[]; parsing: boolean }[] = [];
    const mark = answerAgentStates().mockImplementation(async () => {
      atMark.push({
        hidden: hiddenParts(opened.turn("reply-2")),
        parsing: parsing?.hasAttribute("data-markdown-pending") === true,
      });
      return { unread_replies: 0 };
    });
    await dwellOnNewest(intersections, opened.turn("reply-2"));
    expect(mark.mock.calls.map(([sessionId, body]) => [sessionId, body])).toEqual([
      ["planner", { read_replies: ["reply-1", "reply-2"] }],
    ]);
    expect(atMark).toEqual([{ hidden: [], parsing: true }]);
  } finally {
    cleanup();
    intersections.restore();
    restoreParseWorker();
  }
});

/** Each kind of thread the reading column draws whole, opened in `container`: an early reply read
 *  and folded away, then a short reply and a long one still parsing, both unread. `turns` are its
 *  root, the short reply and the long one. */
const FOLDED_THREADS = [
  {
    kind: "thread",
    open: (container: HTMLElement) =>
      openSelectedThread(
        comment("comment-1", "The plan."),
        [
          bobsReply("comment-2", "An early reply.", 1),
          bobsReply("comment-3", "A short reply.", 2),
          bobsReply("comment-4", PARSED_LATE, 3),
        ],
        { container, readThrough: "2026-10-12T00:01:30Z" }
      ),
    turns: ["comment-1", "comment-3", "comment-4"],
  },
  {
    kind: "Agent conversation",
    open: (container: HTMLElement) =>
      openSelectedConversation(
        [
          plannersReply("reply-1", "An early reply.", 1),
          plannersReply("reply-2", "A short reply.", 2),
          plannersReply("reply-3", PARSED_LATE, 3),
        ],
        ["reply-2", "reply-3"],
        container
      ),
    turns: ["message-1", "reply-2", "reply-3"],
  },
] as const;

/** The ways a thread's order changes with no press in the column it is drawn in: the order
 *  control, drawn outside that column, and another tab's pick of the order every thread shares,
 *  which this tab only hears of. */
const ORDER_CHANGES: readonly (readonly [string, (control: HTMLElement) => Promise<void>])[] = [
  ["the order control outside its column", (control) => userEvent.setup().click(control)],
  [
    "another tab",
    async () => {
      const key = userPreferenceStorageKey("alice", "inbox.thread-order");
      window.localStorage.setItem(key, "newest");
      act(() => {
        window.dispatchEvent(
          new StorageEvent("storage", { key, newValue: "newest", oldValue: null })
        );
      });
    },
  ],
];

for (const thread of FOLDED_THREADS) {
  for (const [change, pick] of ORDER_CHANGES) {
    test(`an opening ${thread.kind} keeps its fold and the reply above one still parsing shown when ${change} turns it newest first`, async () => {
      const worker = installFakeParseWorker();
      const column = readingColumn();
      try {
        const opened = thread.open(column);
        render(
          <QueryClientProvider client={opened.client}>
            <OrderPicker />
          </QueryClientProvider>
        );
        await act(() => worker.waitForRequests(1));
        const [root, above, parsing] = thread.turns;
        const order = () =>
          [...column.querySelectorAll("[data-inbox-thread-turn]")].map((turn) =>
            turn.getAttribute("data-inbox-thread-turn")
          );
        const stillParsing = () =>
          opened.turn(parsing)?.querySelector("[data-markdown-pending]") != null;
        const shown = () => ({
          fold: hiddenParts(
            [...column.querySelectorAll("button")].find(
              (button) => button.textContent === "Show 1 earlier reply"
            )
          ),
          reply: hiddenParts(opened.turn(above)),
        });
        expect(stillParsing(), "cannot decide: the long reply is not parsing").toBe(true);
        expect(order(), "cannot decide: the thread is not drawn oldest first").toEqual([
          root,
          above,
          parsing,
        ]);
        expect(shown(), "before the order changes").toEqual({ fold: [], reply: [] });
        await pick(screen.getByRole("button", { name: "Newest first" }));
        expect(order(), "cannot decide: the thread is not drawn newest first").toEqual([
          root,
          parsing,
          above,
        ]);
        expect(
          stillParsing(),
          "cannot decide: the long reply formatted before the order changed"
        ).toBe(true);
        expect(shown(), "once the thread is drawn newest first").toEqual({ fold: [], reply: [] });
      } finally {
        cleanup();
        column.remove();
        restoreParseWorker();
      }
    });
  }
}

// A root deleted while its thread opens takes no reply, so the reply the reader kept in its box is
// drawn in the box's place, with Discard my draft.
test("an opening thread shows at once the reply kept in its box before it opened when its root is deleted under a reply still parsing", async () => {
  const worker = installFakeParseWorker();
  const kept = "Raise it to five.";
  const replies = [bobsReply("comment-2", PARSED_LATE, 1)];
  try {
    const opened = openSelectedThread(comment("comment-1", "The plan."), replies, { kept });
    await act(() => worker.waitForRequests(1));
    const parsing = opened.turn("comment-2")?.querySelector("[data-markdown-pending]") ?? null;
    expect(parsing, "cannot decide: the long reply is not parsing").not.toBeNull();
    expect(opened.composer()?.value, "cannot decide: the box does not hold the kept reply").toBe(
      kept
    );
    await act(async () => {
      opened.client.setQueryData(["comment", "comment-1"], {
        comment: comment("comment-1", "", {
          deleted_at: "2026-10-12T02:00:00Z",
          deleted_by: { id: "alice", kind: "user" },
        }),
        replies,
      });
    });
    expect(opened.composer() === null, "cannot decide: the box is still drawn").toBe(true);
    expect(
      parsing?.hasAttribute("data-markdown-pending"),
      "cannot decide: the long reply formatted before the root was deleted"
    ).toBe(true);
    const drawn = opened.view.container;
    expect({
      discard: hiddenParts(
        [...drawn.querySelectorAll("button")].find(
          (button) => button.textContent === "Discard my draft"
        )
      ),
      kept: hiddenParts(
        [...drawn.querySelectorAll('[role="status"]')].find((status) =>
          status.textContent?.includes(kept)
        )
      ),
    }).toEqual({ discard: [], kept: [] });
  } finally {
    cleanup();
    restoreParseWorker();
  }
});

test("the agent-turn Markdown keeps the ellipsis rule on a retained edit", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const ask = answeredAsk({
    id: "agent-ask",
    question: "An exceptionally long question title ".repeat(14),
  });
  client.setQueryData(["ask", ask.id], askRead(ask));
  const draw = (trailing: string) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={`Read dispatch://CORE-1/ask/agent-ask. ${trailing}.`}
          preservePaintedNodes
          softBreaks="line"
          surface="agent-turn-text"
          wholeText
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(draw("Before"));
  const anchor = await view.findByRole("link", { name: /…$/ });
  expect(anchor.nextSibling?.textContent).toBe(" Before.");
  view.rerender(draw("After"));
  await waitFor(() => expect(anchor.nextSibling?.textContent).toBe(" After."));
  expect(view.getByRole("link", { name: /…$/ })).toBe(anchor);
});
