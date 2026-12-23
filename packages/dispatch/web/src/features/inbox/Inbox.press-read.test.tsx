import { afterEach, beforeAll, expect, jest, type Mock, spyOn, test } from "bun:test";
import {
  DISPATCH_TIMING_GET_ROUTES,
  DISPATCH_TIMING_HEADER,
  DISPATCH_TIMING_ID_HEADER,
} from "@legion/contracts/dispatch-api-limits";
import type { BlockReadiness } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, type QueryObserverOptions } from "@tanstack/react-query";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useEffect } from "react";
import { flushSync } from "react-dom";

import { inABrowser } from "../../__tests__/app-query-client";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { holdNotifications } from "../../__tests__/commits";
import { onRealTurns, realClock, tick } from "../../__tests__/fake-clock";
import { elementPaint, elementTimingObserver, spyOnRum } from "../../__tests__/first-screen-timing";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { statesOf } from "../../__tests__/registry-states";
import { ApiError, api, createApiClient } from "../../api/client";
import { askThreadQuery, issueQuery } from "../../api/queries";
import { queryRetry } from "../../api/query-client";
import { fetchOrder } from "../../api/query-refresh";
import type {
  Artifact,
  AskRead,
  Comment,
  InboxRow,
  IssueDetails,
  Message,
  MyAnswerRow,
  MyReplyRow,
} from "../../api/types";
import type { ElementPaint } from "../../lib/browser-timing-draws";
import * as timings from "../../lib/browser-timings";
import { INBOX_OPEN_TEXT_BOX_ATTRIBUTE } from "../../lib/inbox-open-end";
import { PRESS_LIMIT_MS } from "../../lib/timing-contract";
import { getAskThread } from "../ask-body/ask-writes";
import { loadedEngine, warmMarkdownRenderer } from "../refs/markdown-engine";
import { ReadTogether, useFirstWaveMounted } from "../refs/reference-reads-together";
import { commentQuery, messageQuery, useReferenceQuery } from "../refs/reference-target";
import { agentRow, plannerAgentRow, replyRow } from "../threads/replies-fixture";
import { answeredAsk, thread as askRead } from "./ask-card-fixture";
import { DOCUMENT_SETTLE_MS } from "./column-limit";
import { decisionReadinessQuery } from "./decision-readiness";
import { answerEntry, answersPage, dismissedAskThread } from "./done-fixture";
import { installInboxApiMocks, issueAsk, mockAskReads } from "./inbox-fixture";
import {
  holdThreadsRead,
  inboxIssue,
  mockIssueReads,
  movableReadingPaneWidth,
  renderInbox,
  rowIds,
  selectedIds,
  shortRow,
} from "./inbox-page-fixture";
import { layDismissedRows } from "./inbox-window-fixture";
import { useAskThreadRead } from "./useAskThreadRead";

beforeAll(warmMarkdownRenderer);
installInboxApiMocks();

const restores: (() => void)[] = [];
afterEach(() => {
  for (const restore of restores.splice(0).reverse()) restore();
});

const root = "pressed-thread";
const comment: Comment = {
  ...commentDeliveryFields(),
  anchor: null,
  ask_id: null,
  author: { id: "alice", kind: "user" },
  body: "The selected comment's words",
  created_at: "2026-10-12T00:00:00Z",
  edited_at: null,
  id: root,
  issue_key: "CORE-1",
  reply_to: null,
  resolved: false,
  resolved_at: null,
  resolved_by: null,
  suggestion: null,
  turn: null,
};
const message: Message = {
  ...messageCorrectionFields(),
  author: { id: "alice", kind: "user" },
  body: "The selected message's words",
  broadcast_id: null,
  created_at: "2026-10-12T00:00:00Z",
  deliveries: [],
  id: root,
  in_reply_to: null,
  issue_key: "CORE-1",
  reply_block: null,
  target: "session:planner",
};

const cases = [
  {
    kind: "issue comment",
    row: replyRow(root),
    key: ["comment", root],
    path: `/comments/${root}`,
    method: "getComment",
    args: [root],
    answer: { comment, replies: [] },
    words: comment.body,
  },
  {
    kind: "project-document comment",
    row: replyRow(root, {
      anchor: {
        artifact_id: "artifact-1",
        block_id: null,
        mark_id: "mark-1",
        orphaned: false,
        quote: "The quoted words",
        version: 1,
      },
      document: { name: "Design notes", project: "CORE", slug: "design-notes" },
      issue: undefined,
    }),
    key: ["comment", root],
    path: `/comments/${root}`,
    method: "getComment",
    args: [root],
    answer: { comment: { ...comment, artifact_id: "artifact-1", issue_key: null }, replies: [] },
    words: comment.body,
  },
  {
    kind: "issue message",
    row: replyRow(root, { kind: "message" }),
    key: ["issue-message", "CORE-1", root],
    path: `/messages/${root}`,
    method: "getMessage",
    args: ["CORE-1", root],
    answer: { message, replies: [] },
    words: message.body,
  },
  ...(["question", "approval", "decision"] as const).map((kind) => ({
    kind: `${kind} ask`,
    row: replyRow(root, { ask_type: kind, kind: "ask" }),
    key: ["ask-thread", root],
    path: `/asks/${root}`,
    method: "getAsk" as const,
    args: [root],
    answer: askRead(answeredAsk({ id: root, options: [] })),
    words: "Which release path?",
  })),
  {
    kind: "Agent conversation",
    row: plannerAgentRow({ thread_id: root, unread_reply_ids: [] }),
    key: ["agents", "planner", "messages"],
    path: "/agents/planner/messages",
    method: "listAgentMessages",
    args: ["planner"],
    answer: [{ message: { ...message, issue_key: null }, replies: [], unread: false }],
    words: message.body,
  },
] as const;

type ReadCase = (typeof cases)[number];

function serve(row: MyReplyRow, asks: InboxRow[] = []) {
  return serveRows([replyRow("not-opened"), row, replyRow("also-not-opened")], asks);
}

/** The Inbox's reads, with `rows` in its thread read and `asks` open. Answers the spy of the
 *  registry's read. */
function serveRows(rows: readonly MyReplyRow[], asks: InboxRow[] = []) {
  const states = spyOn(api, "listAgentStates").mockImplementation(statesOf([]));
  const mocks = [
    spyOn(api, "getInbox").mockResolvedValue(asks),
    spyOn(api, "listMyReplies").mockResolvedValue({
      as_of: "2026-10-12T02:00:00Z",
      limit: 0,
      offset: 0,
      rows: [...rows],
      total: rows.length,
    }),
    spyOn(api, "listAgents").mockResolvedValue([]),
    states,
    mockIssueReads(),
  ];
  restores.push(...mocks.map((mock) => () => mock.mockRestore()));
  return states;
}

/** Done's reads, with none of the Inbox's own open asks: the dismissed threads `dismissed` and the
 *  answers `entries`, with no Agree marks, and Done's list laid out. Answers the spy of the
 *  registry's read. */
function serveDone(entries: readonly MyAnswerRow[], dismissed: readonly MyReplyRow[] = []) {
  restores.push(layDismissedRows("inbox-list", false));
  const states = spyOn(api, "listAgentStates").mockImplementation(statesOf([]));
  const mocks = [
    spyOn(api, "getInbox").mockResolvedValue([]),
    spyOn(api, "listMyReplies").mockResolvedValue({
      as_of: "2026-10-12T02:00:00Z",
      limit: 200,
      offset: 0,
      rows: [...dismissed],
      total: dismissed.length,
    }),
    spyOn(api, "listMyAgreements").mockResolvedValue({ limit: 200, offset: 0, rows: [], total: 0 }),
    spyOn(api, "listMyAnswers").mockResolvedValue(answersPage(entries)),
    spyOn(api, "listAgents").mockResolvedValue([]),
    states,
    mockIssueReads(),
  ];
  restores.push(...mocks.map((mock) => () => mock.mockRestore()));
  return states;
}

function timedVisit() {
  const url = location.href;
  const visibility = elementTimingObserver();
  visibility.observe("/", timings.observeBrowserTimings);
  const rum = spyOnRum("changed");
  history.replaceState(null, "", "/");
  timings.startBrowserVisit("/", "/", "inbox", undefined);
  restores.push(() => {
    timings.identifyBrowserUser(undefined);
    history.replaceState(null, "", url);
    visibility.restore();
    rum.mockRestore();
  });
  let latest: timings.NamedPress | undefined;
  const start = timings.beginNamedPress;
  const begin = spyOn(timings, "beginNamedPress").mockImplementation((...args) => {
    latest = start(...args);
    return latest;
  });
  restores.push(() => begin.mockRestore());
  return { begin, lastPress: () => latest, mark: rum.mark, paint: visibility.emit };
}

/** A click on `row`; one that is not `trusted`, as a script's, opens the row untimed
 *  (`beginNamedPress`). */
function press(row: HTMLElement, trusted = true) {
  const event = new MouseEvent("click", { bubbles: true, cancelable: true, button: 0 });
  if (trusted) Object.defineProperty(event, "isTrusted", { value: true });
  act(() => row.dispatchEvent(event));
}

function threadRead(row: Pick<ReadCase, "answer" | "path" | "words">, refusals = 0) {
  // A body is read once, so a read sent again after a cancel is answered with a Response of its
  // own.
  const response = Promise.withResolvers<() => Response>();
  const sent: { beforeCommit: boolean; headers: Headers }[] = [];
  const transport = createApiClient(async (url, init) => {
    if (!String(url).includes(row.path)) {
      return Response.json({ code: "NOT_FOUND", error: "Not this row's thread." }, { status: 404 });
    }
    sent.push({
      beforeCommit: !selectedIds().some((id) => id === root || id.endsWith(`:${root}`)),
      headers: new Headers(init?.headers),
    });
    if (sent.length <= refusals) {
      return Response.json({ code: "INTERNAL", error: "Refused." }, { status: 500 });
    }
    return (await response.promise)();
  });
  const reads = {
    getAsk: spyOn(api, "getAsk").mockImplementation((...args) => transport.getAsk(...args)),
    getComment: spyOn(api, "getComment").mockImplementation((...args) =>
      transport.getComment(...args)
    ),
    getMessage: spyOn(api, "getMessage").mockImplementation((...args) =>
      transport.getMessage(...args)
    ),
    listAgentMessages: spyOn(api, "listAgentMessages").mockImplementation((...args) =>
      transport.listAgentMessages(...args)
    ),
  };
  restores.push(...Object.values(reads).map((mock) => () => mock.mockRestore()));
  return {
    reads,
    sent,
    answer: async (drawn = () => screen.findByText(row.words)) => {
      await act(async () =>
        response.resolve(() =>
          Response.json(row.answer, {
            headers: { [DISPATCH_TIMING_ID_HEADER]: "9d33c3e5-8b1e-470f-8043-1fa5f1babc57" },
          })
        )
      );
      await drawn();
    },
    refuse: async () => {
      await act(async () =>
        response.resolve(() =>
          Response.json({ code: "THREAD_FORBIDDEN", error: "Access refused" }, { status: 403 })
        )
      );
      await screen.findByText("Could not load this thread.");
    },
  };
}

for (const width of [1440, 1024, 390]) {
  for (const row of cases) {
    test(`a cold ${row.kind} sends its timed read before the selection commits at ${width}px and the body joins it`, async () => {
      restores.push(movableReadingPaneWidth(width).restore);
      serve(row.row);
      const visit = timedVisit();
      const drawing = spyOn(timings, "drawInboxOpenResult");
      restores.push(() => drawing.mockRestore());
      const read = threadRead(row);
      const client = new QueryClient({
        defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
      });
      const { unmount } = renderInbox(width === 1440 ? "/?item=reply:not-opened" : "/", {
        client,
        main: true,
      });
      try {
        const id = `${row.row.kind === "agent" ? "agent" : "reply"}:${root}`;
        await waitFor(() => expect(rowIds()).toContain(id));
        expect(read.sent).toEqual([]);
        press(shortRow(id));
        const timing = visit.lastPress();
        expect(read.sent.map((request) => request.beforeCommit)).toEqual([true]);
        // An Agent conversation's list read names no root before its signal.
        const noRoot = row.method === "listAgentMessages" ? [undefined] : [];
        expect(read.reads[row.method]).toHaveBeenCalledWith(
          ...row.args,
          timing,
          ...noRoot,
          expect.any(AbortSignal)
        );
        expect(read.sent[0]?.headers.get(DISPATCH_TIMING_HEADER)).toBe("1");
        expect(timing?.requestStartedAt).toBeDefined();
        await waitFor(() => expect(selectedIds()).toEqual([id]));
        await read.answer();
        expect(client.getQueryData<object>(row.key)).toEqual(row.answer);
        expect(read.sent).toHaveLength(1);
        if (row.method === "listAgentMessages") {
          expect(fetchOrder(client, row.key).answered).toBeGreaterThan(0);
        }
        expect(drawing).toHaveBeenCalledWith(
          timing,
          expect.any(String),
          expect.any(Function),
          true,
          expect.stringMatching(new RegExp(`^inbox-open:[^:]+:${root}:$`))
        );
        const targets = await waitFor(() => {
          const drawn = [
            ...document.querySelectorAll<HTMLElement>(
              `[elementtiming^="inbox-open:"][elementtiming*=":${root}:"]`
            ),
          ];
          expect(drawn.length).toBeGreaterThan(0);
          return drawn;
        });
        const scroller = screen.getByTestId("inbox-pane-scroller");
        scroller.getBoundingClientRect = () => new DOMRect(0, 0, 400, 600);
        for (const target of targets) {
          target.getBoundingClientRect = () => new DOMRect(0, 0, 200, 20);
          const body = target.closest<HTMLElement>("[data-inbox-open-body]");
          if (body !== null) body.getBoundingClientRect = () => new DOMRect(0, 0, 200, 20);
        }
        const paintedAt = performance.now();
        visit.paint(targets.map((target) => elementPaint(target, paintedAt)));
        expect(visit.mark).toHaveBeenCalledWith(
          "dispatch.inbox.open",
          expect.objectContaining({
            render_source: "element",
            request_id: "9d33c3e5-8b1e-470f-8043-1fa5f1babc57",
            request_start_ms: (timing?.requestStartedAt ?? 0) - (timing?.started ?? 0),
          })
        );
      } finally {
        unmount();
        client.clear();
      }
    });
  }
}

for (const row of cases.filter(
  (row) => row.method === "getComment" || row.method === "getMessage"
)) {
  test(`a pressed ${row.kind} draws without reading its owner's whole list`, async () => {
    serve(row.row);
    const read = threadRead(row);
    const lists = [
      spyOn(api, "listComments").mockResolvedValue([]),
      spyOn(api, "listArtifactComments").mockResolvedValue([]),
      spyOn(api, "listIssueMessages").mockResolvedValue([]),
    ];
    restores.push(...lists.map((list) => () => list.mockRestore()));
    const { unmount, queryClient } = renderInbox("/");
    try {
      await waitFor(() => expect(rowIds()).toContain(`reply:${root}`));
      press(shortRow(`reply:${root}`));
      expect(lists.map((list) => list.mock.calls.length)).toEqual([0, 0, 0]);
      await read.answer();
      expect(lists.map((list) => list.mock.calls.length)).toEqual([0, 0, 0]);
    } finally {
      unmount();
      queryClient.clear();
    }
  });
}

// The thread draws once the registry has named the sessions its bylines name (`ThreadBody`), so a
// Reply row's newest reply's author, a session here, is read at the press rather than after the
// thread's own read has answered.
for (const row of cases.filter((candidate) => candidate.row.kind !== "agent")) {
  test(`a pressed ${row.kind} sends the registry's read of the session its row names beside its own read`, async () => {
    restores.push(movableReadingPaneWidth(1440).restore);
    const states = serve(row.row);
    timedVisit();
    const read = threadRead(row);
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
    });
    const { unmount } = renderInbox("/?item=reply:not-opened", { client, main: true });
    const namesReplier = () =>
      states.mock.calls.filter(([sessions]) => sessions.includes(row.row.reply.author.id));
    try {
      await waitFor(() => expect(rowIds()).toContain(`reply:${root}`));
      expect(namesReplier()).toEqual([]);
      press(shortRow(`reply:${root}`));
      expect(read.sent).toHaveLength(1);
      expect(namesReplier()).toHaveLength(1);
      await read.answer();
    } finally {
      unmount();
      client.clear();
    }
  });
}

// A question's card names its asker (`ReadingPane`), and its row already says who that is, so the
// press reads the asker's registry state before the selection commits, rather than once the card's
// readers mount.
test("a pressed question sends the registry's read of its asker before the selection commits", async () => {
  restores.push(movableReadingPaneWidth(1440).restore);
  const asked = issueAsk({ author: { id: "asker-1", kind: "session" }, id: "pressed-ask" });
  const states = serve(replyRow("unrelated"), [asked]);
  const asks: boolean[] = [];
  states.mockImplementation((sessions, roles) => {
    if (sessions.includes("asker-1")) asks.push(!selectedIds().includes(asked.id));
    return statesOf([])(sessions, roles);
  });
  timedVisit();
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
  const { unmount } = renderInbox("/?item=reply:not-opened", { client, main: true });
  try {
    await waitFor(() => expect(rowIds()).toContain(asked.id));
    expect(asks).toEqual([]);
    press(shortRow(asked.id));
    await waitFor(() => expect(selectedIds()).toEqual([asked.id]));
    expect(asks).toEqual([true]);
  } finally {
    unmount();
    client.clear();
  }
});

/** The reader's answer to another ask, the row Done opens on. */
const otherAnswer = answerEntry({
  ask_id: "ask-other",
  at: "2026-10-08T02:00:00Z",
  event_id: 102,
  question: "Another question?",
  ref: "/issues/CORE-1/asks/ask-other",
});

/** Done's answers: the reader's answer to the ask `root`, and to another ask. */
const doneAnswers = [
  answerEntry({ ask_id: root, ref: `/issues/CORE-1/asks/${root}` }),
  otherAnswer,
];

/** The read of the ask `root` that Done's row of it opens with. */
const doneRead = {
  answer: askRead(answeredAsk({ id: root, options: [] })),
  path: `/asks/${root}`,
  words: "Which release path?",
};

/** Waits for the reading column's card of the ask `root`, and answers it. */
const doneCard = () =>
  waitFor(() => {
    const card = document.querySelector<HTMLElement>(
      `#inbox-pane :is([data-ask-card="${root}"], [data-ask-record="${root}"])`
    );
    if (card === null) throw new Error("The card of the ask is not drawn yet.");
    return card;
  });

// Done's row of an ask opens the ask's own card, read from the ask, with the thread the reader
// dismissed where the row carries it: the press sends that read, as a Reply row's on an ask does,
// rather than leave it to the card once the selection has committed.
for (const done of [
  { dismissed: [], id: root, kind: "Done row" },
  {
    dismissed: [dismissedAskThread(root, "2026-10-12T01:00:00Z")],
    id: `reply:${root}`,
    kind: "Done row carrying the thread the reader dismissed",
  },
]) {
  test(`a cold ${done.kind} sends its ask's timed read and the registry's read of the sessions it names before the selection commits, and the card joins the read`, async () => {
    restores.push(movableReadingPaneWidth(1440).restore);
    const states = serveDone(doneAnswers, done.dismissed);
    const visit = timedVisit();
    const read = threadRead(doneRead);
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
    });
    const { unmount } = renderInbox("/?show=done&item=ask-other", { client, main: true });
    // The dismissed thread's newest reply is the session s1's (`replyRow`).
    const namesReplier = () => states.mock.calls.filter(([sessions]) => sessions.includes("s1"));
    try {
      await waitFor(() => expect(rowIds()).toContain(done.id));
      expect(read.sent).toEqual([]);
      expect(namesReplier()).toEqual([]);
      press(shortRow(done.id));
      const timing = visit.lastPress();
      if (timing?.name !== "dispatch.inbox.open") throw new Error("The open was not timed");
      expect(read.sent.map((request) => request.beforeCommit)).toEqual([true]);
      expect(read.reads.getAsk).toHaveBeenCalledWith(root, timing, expect.any(AbortSignal));
      expect(read.sent[0]?.headers.get(DISPATCH_TIMING_HEADER)).toBe("1");
      expect(timing.requestOut).toBe(DISPATCH_TIMING_GET_ROUTES.ask);
      expect(namesReplier()).toHaveLength(done.dismissed.length);
      await waitFor(() => expect(selectedIds()).toEqual([done.id]));
      await read.answer(doneCard);
      expect(client.getQueryData<object>(["ask-thread", root])).toEqual(doneRead.answer);
      expect(read.sent).toHaveLength(1);
    } finally {
      unmount();
      client.clear();
    }
  });
}

for (const state of ["cached", "in flight"] as const) {
  test(`a ${state} thread gets no extra press read or timing attribution`, async () => {
    const row = cases[0];
    serve(row.row);
    const { lastPress } = timedVisit();
    const read = threadRead(row);
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
    });
    if (state === "cached") client.setQueryData(row.key, row.answer);
    else void client.fetchQuery({ queryKey: row.key, queryFn: () => api.getComment(root) });
    const { unmount } = renderInbox("/", { client });
    try {
      await waitFor(() => expect(rowIds()).toContain(`reply:${root}`));
      const before = read.sent.length;
      press(shortRow(`reply:${root}`));
      await waitFor(() => expect(selectedIds()).toEqual([`reply:${root}`]));
      expect(read.sent).toHaveLength(before);
      expect(lastPress()?.attempted).toBe(false);
      expect(lastPress()?.requestStartedAt).toBeUndefined();
      if (state === "in flight") {
        expect(read.reads.getComment.mock.calls).toEqual([[root]]);
        await read.answer();
      } else {
        await screen.findByText(row.words);
        expect(read.reads.getComment).not.toHaveBeenCalled();
      }
    } finally {
      unmount();
      client.clear();
    }
  });
}

for (const row of cases.filter(
  (row) => row.method === "getComment" || row.method === "getMessage"
)) {
  test(`a cached ${row.kind} that a live event made stale is read again, timed, at its press, and the open draws only that read`, async () => {
    serve(row.row);
    const { lastPress } = timedVisit();
    const read = threadRead(row);
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
    });
    const staleWords = "The words before the event";
    client.setQueryData(
      row.key,
      "comment" in row.answer
        ? { ...row.answer, comment: { ...row.answer.comment, body: staleWords } }
        : { ...row.answer, message: { ...row.answer.message, body: staleWords } }
    );
    await client.invalidateQueries({ queryKey: row.key, refetchType: "none" });
    const { unmount } = renderInbox("/", { client });
    try {
      await waitFor(() => expect(rowIds()).toContain(`reply:${root}`));
      press(shortRow(`reply:${root}`));
      expect(read.sent.map((request) => request.beforeCommit)).toEqual([true]);
      expect(read.sent[0]?.headers.get(DISPATCH_TIMING_HEADER)).toBe("1");
      expect(lastPress()?.requestStartedAt).toBeDefined();
      await waitFor(() => expect(selectedIds()).toEqual([`reply:${root}`]));
      expect(screen.queryByText(staleWords)).toBeNull();
      await read.answer();
      expect(screen.queryByText(staleWords)).toBeNull();
      expect(read.sent).toHaveLength(1);
    } finally {
      unmount();
      client.clear();
    }
  });

  test(`a reopened ${row.kind} whose read a live event made stale draws none of that read`, async () => {
    restores.push(movableReadingPaneWidth(1440).restore);
    serve(row.row);
    const read = threadRead(row);
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
    });
    const { unmount } = renderInbox("/?item=reply:not-opened", { client, main: true });
    try {
      await waitFor(() => expect(rowIds()).toContain(`reply:${root}`));
      press(shortRow(`reply:${root}`));
      await read.answer();
      press(shortRow("reply:also-not-opened"));
      await waitFor(() => expect(screen.queryByText(row.words)).toBeNull());
      await client.invalidateQueries({ queryKey: row.key, refetchType: "none" });
      // The read after the event stays out, so whatever the reopened thread draws is the read
      // it held from before the event.
      read.reads[row.method].mockReturnValue(Promise.withResolvers<never>().promise);
      press(shortRow(`reply:${root}`));
      await waitFor(() => expect(selectedIds()).toEqual([`reply:${root}`]));
      expect(screen.queryByText(row.words)).toBeNull();
    } finally {
      unmount();
      client.clear();
    }
  });
}

test("merely visible, hovered and keyboard-skipped rows start no thread reads", async () => {
  serve(cases[0].row);
  const read = threadRead(cases[0]);
  const { unmount, queryClient } = renderInbox();
  try {
    const id = `reply:${root}`;
    await waitFor(() => expect(rowIds()).toContain(id));
    const user = userEvent.setup();
    await user.hover(shortRow(id));
    act(() => shortRow(id).focus());
    await user.keyboard("jk");
    expect(read.sent).toEqual([]);
    expect(selectedIds()).toEqual([]);
  } finally {
    unmount();
    queryClient.clear();
  }
});

test("a press read keeps unspecified retries and the client's query-specific defaults", async () => {
  await inABrowser(async () => {
    const row = cases[0];
    serve(row.row);
    const { lastPress } = timedVisit();
    const read = threadRead(row, 1);
    const client = new QueryClient({
      defaultOptions: { queries: { retryDelay: 0, staleTime: 30_000 } },
    });
    client.setQueryDefaults(["comment"], { gcTime: 12_345, staleTime: 45_000 });
    const { unmount } = renderInbox("/", { client });
    try {
      await waitFor(() => expect(rowIds()).toContain(`reply:${root}`));
      press(shortRow(`reply:${root}`));
      const firstOptions = client.getQueryCache().find({ queryKey: row.key })?.options as
        | QueryObserverOptions
        | undefined;
      expect(firstOptions?.retry).toBeUndefined();
      expect(firstOptions?.retryDelay).toBe(0);
      expect(firstOptions?.staleTime).toBe(45_000);
      expect(firstOptions?.gcTime).toBe(12_345);
      await waitFor(() => expect(read.sent).toHaveLength(2));
      await read.answer();
      const timing = lastPress();
      expect(read.reads.getComment.mock.calls).toEqual([
        [root, timing, expect.any(AbortSignal)],
        [root, timing, expect.any(AbortSignal)],
      ]);
      expect(read.sent.map((request) => request.headers.get(DISPATCH_TIMING_HEADER))).toEqual([
        "1",
        "1",
      ]);
      expect(timing?.attempts).toBe(2);
      const mountedOptions = client.getQueryCache().find({ queryKey: row.key })?.options as
        | QueryObserverOptions
        | undefined;
      expect(mountedOptions?.retry).toBe(firstOptions?.retry);
      expect(mountedOptions?.retryDelay).toBe(firstOptions?.retryDelay);
      expect(mountedOptions?.staleTime).toBe(firstOptions?.staleTime);
      expect(mountedOptions?.gcTime).toBe(firstOptions?.gcTime);
    } finally {
      unmount();
      client.clear();
    }
  });
});

test("a refused pressed thread ends its open when its read is given up", async () => {
  serve(cases[0].row);
  const { lastPress, mark } = timedVisit();
  const read = threadRead(cases[0]);
  const { unmount, queryClient } = renderInbox();
  try {
    await waitFor(() => expect(rowIds()).toContain(`reply:${root}`));
    press(shortRow(`reply:${root}`));
    expect(read.sent.map((request) => request.beforeCommit)).toEqual([true]);
    await read.refuse();
    expect(lastPress()?.marked).toBe(true);
    expect(mark).not.toHaveBeenCalled();
    expect(read.sent).toHaveLength(1);
  } finally {
    unmount();
    queryClient.clear();
  }
});

// A second press on the row being read starts no second open. Leaving the row cancels its read
// (the comment read takes its query's AbortSignal), so a press that returns to it while that read
// was out sends the read again at the press, before the selection commits, timed for the return,
// and that open ends at the paint of the result its own read brought.
//
// Control: startOpen sending no press read (startInboxRowRead skipped for a timed press) leaves
// the pane's own read to go after the commit, and the row fails on the reads' beforeCommit.
test("repeated presses keep one open, and a return after the read was cancelled reads again and ends at its paint", async () => {
  restores.push(movableReadingPaneWidth(1440).restore);
  serve(cases[0].row);
  const visit = timedVisit();
  const drawing = spyOn(timings, "drawInboxOpenResult");
  restores.push(() => drawing.mockRestore());
  const read = threadRead(cases[0]);
  const { unmount, queryClient } = renderInbox("/?item=reply:not-opened", { main: true });
  try {
    await waitFor(() => expect(rowIds()).toContain(`reply:${root}`));
    press(shortRow(`reply:${root}`));
    const original = visit.lastPress();
    press(shortRow(`reply:${root}`));
    expect(visit.begin).toHaveBeenCalledTimes(1);
    press(shortRow("reply:also-not-opened"));
    press(shortRow(`reply:${root}`));
    const returned = visit.lastPress();
    expect(returned).not.toBe(original);
    await read.answer();
    const rootReads = read.reads.getComment.mock.calls.filter(([id]) => id === root);
    expect(rootReads).toEqual([
      [root, original, expect.any(AbortSignal)],
      [root, returned, expect.any(AbortSignal)],
    ]);
    expect(rootReads.map(([, , signal]) => signal?.aborted)).toEqual([true, false]);
    expect(read.sent.map((request) => request.beforeCommit)).toEqual([true, true]);
    expect(returned?.attempted).toBe(true);
    expect(returned?.requestStartedAt).toBeDefined();
    expect(drawing).toHaveBeenCalledWith(
      returned,
      expect.any(String),
      expect.any(Function),
      true,
      expect.stringMatching(new RegExp(`^inbox-open:[^:]+:${root}:$`))
    );
    const targets = [
      ...document.querySelectorAll<HTMLElement>(
        `[elementtiming^="inbox-open:"][elementtiming*=":${root}:"]`
      ),
    ];
    expect(targets.length).toBeGreaterThan(0);
    screen.getByTestId("inbox-pane-scroller").getBoundingClientRect = () =>
      new DOMRect(0, 0, 400, 600);
    for (const target of targets) {
      target.getBoundingClientRect = () => new DOMRect(0, 0, 200, 20);
      const body = target.closest<HTMLElement>("[data-inbox-open-body]");
      if (body !== null) body.getBoundingClientRect = () => new DOMRect(0, 0, 200, 20);
    }
    visit.paint(targets.map((target) => elementPaint(target, performance.now())));
    expect(visit.mark).toHaveBeenCalledTimes(1);
    expect(visit.mark).toHaveBeenCalledWith(
      "dispatch.inbox.open",
      expect.objectContaining({
        render_source: "element",
        request_start_ms: (returned?.requestStartedAt ?? 0) - (returned?.started ?? 0),
      })
    );
  } finally {
    unmount();
    queryClient.clear();
  }
});

const decisionRoot = "pressed-decision";
const decisionRow = replyRow(decisionRoot, {
  ask_type: "decision",
  issue: { key: "CORE-7", title: "Ship it" },
  kind: "ask",
  ref: `/issues/CORE-7/asks/${decisionRoot}`,
});

/** The decision block's thread listed as `serveRows` lists it, by default its Reply row beside two
 *  others, its ask's read held until `answer`, and each read of its document counted: its issue's,
 *  its block's readiness and the document itself, the last two held out. */
function serveDecision(serveRows = () => serve(decisionRow)) {
  serveRows();
  const ask = Promise.withResolvers<AskRead>();
  const reads = {
    artifact: spyOn(api, "getArtifact").mockImplementation(() => new Promise(() => {})),
    ask: spyOn(api, "getAsk").mockImplementation(() => ask.promise),
    readiness: spyOn(api, "blockReadiness").mockImplementation(() => new Promise(() => {})),
  };
  restores.push(...Object.values(reads).map((mock) => () => mock.mockRestore()));
  const issues = api.getIssue as Mock<typeof api.getIssue>;
  return {
    answer: () =>
      act(async () => {
        ask.resolve(
          askRead(
            answeredAsk({
              block_artifact: { id: "artifact-7", primary: true, slug: "spec" },
              block_id: "ship_it",
              id: decisionRoot,
              issue_key: "CORE-7",
              options: [],
            })
          )
        );
        await ask.promise;
      }),
    issueReads: () => issues.mock.calls.filter(([key]) => key === "CORE-7").length,
    reads,
  };
}

/** The decision block's rows, each with the address that lists it beside a row already open: its
 *  Reply row, and Done's row of the decision carrying that thread, which the reader dismissed. */
const decisionListings = [
  { address: "/?item=reply:not-opened", kind: "Reply row", serveRows: () => serve(decisionRow) },
  {
    address: "/?show=done&item=ask-other",
    kind: "Done row carrying its dismissed thread",
    serveRows: () =>
      serveDone(
        [
          answerEntry({
            ask_id: decisionRoot,
            ask_kind: "decision",
            owner: { issue: { key: "CORE-7", title: "Ship it" } },
            ref: decisionRow.ref,
          }),
          otherAnswer,
        ],
        [{ ...decisionRow, dismissed_at: "2026-10-12T01:00:00Z" }]
      ),
  },
];

for (const listing of decisionListings) {
  test(`a pressed decision block's ${listing.kind} sends its document's issue and readiness reads as its ask answers, before the column draws the ask, and the column reads each once`, async () => {
    restores.push(movableReadingPaneWidth(1440).restore);
    const decision = serveDecision(listing.serveRows);
    timedVisit();
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
    });
    const { unmount } = renderInbox(listing.address, { client, main: true });
    try {
      const id = `reply:${decisionRoot}`;
      await waitFor(() => expect(rowIds()).toContain(id));
      press(shortRow(id));
      await waitFor(() => expect(selectedIds()).toEqual([id]));
      expect(decision.issueReads()).toBe(0);
      expect(decision.reads.readiness).not.toHaveBeenCalled();
      // No observer hears the ask's answer while TanStack holds its notifications, so the column
      // has not drawn the ask: whatever reads go out now went out from the answer itself.
      const held = holdNotifications();
      restores.push(held.tell);
      await decision.answer();
      expect(decision.issueReads()).toBe(1);
      expect(
        decision.reads.readiness.mock.calls.map(([artifact, block]) => [artifact, block])
      ).toEqual([["artifact-7", "ship_it"]]);
      held.tell();
      await waitFor(() =>
        expect(document.querySelector('[data-inbox-pane-body="ask"]')).not.toBeNull()
      );
      expect(decision.issueReads()).toBe(1);
      expect(decision.reads.readiness).toHaveBeenCalledTimes(1);
    } finally {
      unmount();
      client.clear();
    }
  });
}

test("a pressed decision block's Reply row whose tab goes hidden before its ask answers sends its document's issue and readiness reads while it is selected", async () => {
  restores.push(movableReadingPaneWidth(1440).restore);
  const decision = serveDecision();
  timedVisit();
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
  const { unmount } = renderInbox("/?item=reply:not-opened", { client, main: true });
  try {
    const id = `reply:${decisionRoot}`;
    await waitFor(() => expect(rowIds()).toContain(id));
    press(shortRow(id));
    await waitFor(() => expect(selectedIds()).toEqual([id]));
    act(() => {
      Object.defineProperty(document, "hidden", { configurable: true, value: true });
      document.dispatchEvent(new Event("visibilitychange"));
    });
    // No observer hears the ask's answer while TanStack holds its notifications, so the column
    // has not drawn the ask: whatever reads go out now went out from the answer itself.
    const held = holdNotifications();
    restores.push(held.tell);
    await decision.answer();
    expect(selectedIds()).toEqual([id]);
    expect(decision.issueReads()).toBe(1);
    expect(
      decision.reads.readiness.mock.calls.map(([artifact, block]) => [artifact, block])
    ).toEqual([["artifact-7", "ship_it"]]);
  } finally {
    unmount();
    client.clear();
  }
});

test("a pressed decision question sends its document's issue and readiness reads before the selection commits, and the column reads each once", async () => {
  restores.push(movableReadingPaneWidth(1440).restore);
  const asked = issueAsk({
    block_artifact: { id: "artifact-7", primary: true, slug: "spec" },
    block_id: "ship_it",
    id: "pressed-decision-ask",
    issue: { assignee: "alice", key: "CORE-7", title: "Ship it" },
    issue_key: "CORE-7",
  });
  serve(replyRow("unrelated"), [asked]);
  // Each read records whether the selection had yet to commit, and so the column to mount, as it
  // went out.
  const issueReads: boolean[] = [];
  (api.getIssue as Mock<typeof api.getIssue>).mockImplementation(async (key) => {
    if (key === "CORE-7") issueReads.push(!selectedIds().includes(asked.id));
    return { closed_at: null } as unknown as IssueDetails;
  });
  const readinessReads: (readonly [string, string, boolean])[] = [];
  const held = [
    spyOn(api, "blockReadiness").mockImplementation((artifact, block) => {
      readinessReads.push([artifact, block, !selectedIds().includes(asked.id)]);
      return new Promise(() => {});
    }),
    spyOn(api, "getArtifact").mockImplementation(() => new Promise(() => {})),
  ];
  restores.push(...held.map((mock) => () => mock.mockRestore()));
  timedVisit();
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
  const { unmount } = renderInbox("/?item=reply:not-opened", { client, main: true });
  try {
    await waitFor(() => expect(rowIds()).toContain(asked.id));
    expect(issueReads).toEqual([]);
    expect(readinessReads).toEqual([]);
    press(shortRow(asked.id));
    await waitFor(() => expect(selectedIds()).toEqual([asked.id]));
    await screen.findByRole("status", { name: "Opening the document" });
    expect(issueReads).toEqual([true]);
    expect(readinessReads).toEqual([["artifact-7", "ship_it", true]]);
  } finally {
    unmount();
    client.clear();
  }
});

/** The decision block `ship_it` as its document holds it. */
const SHIP_IT_BLOCK = ":::ask{#ship_it}\nShip behind a flag?\n\n- Ship: Release it\n- Hold\n:::\n";

// A decision question comes with its facts in its row, so the read its result waits on is its
// block's readiness: the press times that read, and the mark names it, which joins the open to the
// server's line for that read.
test("a pressed decision question's mark names its block's readiness read, timed for its press", async () => {
  restores.push(movableReadingPaneWidth(1440).restore);
  const asked = issueAsk({
    block_artifact: { id: "artifact-7", primary: true, slug: "spec" },
    block_id: "ship_it",
    id: "pressed-decision-ask",
    issue: { assignee: "alice", key: "CORE-7", title: "Ship it" },
    issue_key: "CORE-7",
    options: [{ description: "Release it", label: "Ship" }, { label: "Hold" }],
    question: "Ship behind a flag?",
  });
  serve(replyRow("unrelated"), [asked]);
  (api.getIssue as Mock<typeof api.getIssue>).mockResolvedValue({
    closed_at: null,
  } as unknown as IssueDetails);
  const node = loadedEngine()?.parse(SHIP_IT_BLOCK)?.firstChild;
  if (node?.type.name !== "ask") throw new Error("the engine parsed no decision block");
  const readiness: BlockReadiness = {
    admission: { state: "writable" },
    ask: null,
    document: `sha256:${"a".repeat(64)}`,
    node: node.toJSON(),
  };
  const response = Promise.withResolvers<Response>();
  const sent: Headers[] = [];
  const transport = createApiClient(async (_url, init) => {
    sent.push(new Headers(init?.headers));
    return response.promise;
  });
  const held = [
    spyOn(api, "blockReadiness").mockImplementation((...args) => transport.blockReadiness(...args)),
    spyOn(api, "getArtifact").mockImplementation(() => new Promise(() => {})),
  ];
  restores.push(...held.map((mock) => () => mock.mockRestore()));
  const visit = timedVisit();
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
  const { unmount } = renderInbox("/?item=reply:not-opened", { client, main: true });
  try {
    await waitFor(() => expect(rowIds()).toContain(asked.id));
    // The column builds the document instead of the early form where the decision's reads stay
    // out past the open's target (`EARLY_READ_GRACE_MS`), and builds it beside one drawn once the
    // selection settles (`DOCUMENT_SETTLE_MS`). On the fake clock neither timer comes, so the
    // early form is the result however long the machine takes to answer the held read.
    jest.useFakeTimers();
    try {
      press(shortRow(asked.id));
      await tick(1);
      await onRealTurns(
        () => sent.length === 1 && selectedIds().join() === asked.id,
        "the decision selected and its readiness read sent"
      );
      expect(sent.map((headers) => headers.get(DISPATCH_TIMING_HEADER))).toEqual(["1"]);
      await act(async () =>
        response.resolve(
          Response.json(readiness, {
            headers: { [DISPATCH_TIMING_ID_HEADER]: "9d33c3e5-8b1e-470f-8043-1fa5f1babc57" },
          })
        )
      );
      const tagged = `[elementtiming^="inbox-open:"][elementtiming*=":${asked.id}:"]`;
      const drawn = () => {
        const early = document.querySelector(`[data-inbox-pane-early] [data-inbox-decision]`);
        return early === null ? [] : [...early.querySelectorAll<HTMLElement>(tagged)];
      };
      await onRealTurns(() => drawn().length > 0, "the decision's early form, tagged");
      const targets = drawn();
      screen.getByTestId("inbox-pane-scroller").getBoundingClientRect = () =>
        new DOMRect(0, 0, 400, 600);
      for (const element of [
        ...targets,
        ...document.querySelectorAll<HTMLElement>("[data-inbox-open-body]"),
      ]) {
        element.getBoundingClientRect = () => new DOMRect(0, 0, 200, 20);
      }
      // A paint comes in a frame after the one that put the early form in the page.
      await tick(1);
      const paintedAt = performance.now();
      act(() => visit.paint(targets.map((target) => elementPaint(target, paintedAt))));
      expect(visit.mark).toHaveBeenCalledWith(
        "dispatch.inbox.open",
        expect.objectContaining({
          render_source: "element",
          request_id: "9d33c3e5-8b1e-470f-8043-1fa5f1babc57",
          request_route: "/api/v2/artifacts/{id}/blocks/{block_id}/readiness",
        })
      );
    } finally {
      realClock();
    }
  } finally {
    unmount();
    client.clear();
  }
});

// A readiness read already out at the press is not the press's to time, but the decision's result
// still waits on it: an open still waiting at its bound names that read pending.
test("a pressed decision question whose readiness read was already out names it pending at its bound", async () => {
  restores.push(movableReadingPaneWidth(1440).restore);
  const asked = issueAsk({
    block_artifact: { id: "artifact-7", primary: true, slug: "spec" },
    block_id: "ship_it",
    id: "pressed-decision-ask",
    issue: { assignee: "alice", key: "CORE-7", title: "Ship it" },
    issue_key: "CORE-7",
  });
  serve(replyRow("unrelated"), [asked]);
  (api.getIssue as Mock<typeof api.getIssue>).mockResolvedValue({
    closed_at: null,
  } as unknown as IssueDetails);
  const held = [
    spyOn(api, "blockReadiness").mockImplementation(() => new Promise(() => {})),
    spyOn(api, "getArtifact").mockImplementation(() => new Promise(() => {})),
    spyOn(api, "getArtifactText").mockImplementation(() => new Promise(() => {})),
  ];
  restores.push(...held.map((mock) => () => mock.mockRestore()));
  const visit = timedVisit();
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
  void client.prefetchQuery(decisionReadinessQuery("artifact-7", "ship_it"));
  const { unmount } = renderInbox("/?item=reply:not-opened", { client, main: true });
  try {
    await waitFor(() => expect(rowIds()).toContain(asked.id));
    jest.useFakeTimers();
    try {
      press(shortRow(asked.id));
      await tick(PRESS_LIMIT_MS);
      expect(selectedIds()).toEqual([asked.id]);
      expect(visit.mark.mock.calls).toEqual([
        [
          "dispatch.inbox.open",
          expect.objectContaining({
            over_bound_ms: PRESS_LIMIT_MS,
            request_pending: true,
            request_route: "/api/v2/artifacts/{id}/blocks/{block_id}/readiness",
          }),
        ],
      ]);
    } finally {
      realClock();
    }
  } finally {
    unmount();
    client.clear();
  }
});

for (const timed of [true, false]) {
  test(`a reader who leaves ${timed ? "a timed" : "an untimed"} press of a decision block's Reply row before its ask answers sends no read of its document`, async () => {
    restores.push(movableReadingPaneWidth(1440).restore);
    const decision = serveDecision();
    timedVisit();
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
    });
    const { unmount } = renderInbox("/?item=reply:not-opened", { client, main: true });
    try {
      await waitFor(() => expect(rowIds()).toContain(`reply:${decisionRoot}`));
      jest.useFakeTimers();
      try {
        press(shortRow(`reply:${decisionRoot}`), timed);
        press(shortRow("reply:also-not-opened"), timed);
        await onRealTurns(
          () => selectedIds().join() === "reply:also-not-opened",
          "the row after it selected"
        );
        await decision.answer();
        // Past the settle, after which a column still showing the row would read its document.
        await tick(DOCUMENT_SETTLE_MS * 2);
        expect(decision.issueReads()).toBe(0);
        expect(decision.reads.readiness).not.toHaveBeenCalled();
        expect(decision.reads.artifact).not.toHaveBeenCalled();
      } finally {
        realClock();
      }
    } finally {
      unmount();
      client.clear();
    }
  });
}

/** A decision block's footer in a document: it reads its ask's thread (`useAskThreadRead`). */
function DecisionFooter({ id }: { id: string }): ReactNode {
  useAskThreadRead({ ask: { id, issue_key: "CORE-7" }, getAskThread });
  return null;
}

/** A document's link to a comment: it reads the comment (`useReferenceQuery`). */
function CommentLink({ id }: { id: string }): ReactNode {
  useReferenceQuery(commentQuery(id));
  return null;
}

/** A document's link to an issue message: it reads the message (`useReferenceQuery`). */
function MessageLink({ id }: { id: string }): ReactNode {
  useReferenceQuery(messageQuery("CORE-1", id));
  return null;
}

/** Hands the row what lets the document's first wave go (`useFirstWaveMounted`). */
function FirstWave({ wave }: { wave: { letGo?: () => void } }): ReactNode {
  const letGo = useFirstWaveMounted();
  useEffect(() => {
    wave.letGo = letGo;
  }, [letGo, wave]);
  return null;
}

/** The reads of a document drawn beside the list, gathered and held while its first wave mounts
 *  (`ReadTogether`): `reader` reads there, beside a link to a comment no row opens. `letGo` lets
 *  the first wave go, as the document does once those reads have mounted; each read of several
 *  records the page then sends is recorded (`sent`), and none answers. `gone` waits, once the
 *  page has unmounted, for the turn its reads send what they still hold (`ReadsTogether.close`),
 *  so that request reaches this row's stub rather than the next row's or the network. */
function documentReads(reader: ReactNode) {
  const batched = spyOn(api, "getReferenceReads").mockImplementation(() => new Promise(() => {}));
  restores.push(() => batched.mockRestore());
  const wave: { letGo?: () => void } = {};
  return {
    beside: (
      <ReadTogether>
        {reader}
        <CommentLink id="linked-comment" />
        <FirstWave wave={wave} />
      </ReadTogether>
    ),
    gone: () => {
      const { promise, resolve } = Promise.withResolvers<void>();
      setTimeout(resolve, 0);
      return promise;
    },
    letGo: () => act(() => wave.letGo?.()),
    sent: () => batched.mock.calls.map(([reads]) => reads),
  };
}

const gatheredCases = [
  {
    kind: "decision",
    row: replyRow(root, {
      ask_type: "decision",
      issue: { key: "CORE-7", title: "Ship it" },
      kind: "ask",
      ref: `/issues/CORE-7/asks/${root}`,
    }),
    key: ["ask-thread", root],
    path: `/asks/${root}`,
    method: "getAsk" as const,
    args: [root],
    answer: askRead(
      answeredAsk({
        block_artifact: { id: "artifact-7", primary: true, slug: "spec" },
        block_id: "ship_it",
        id: root,
        issue_key: "CORE-7",
        options: [],
      })
    ),
    words: "Which release path?",
    // The column opens a decision in its document, not as an ask's card.
    drawn: () => screen.findByRole("status", { name: "Opening the document" }),
    reader: <DecisionFooter id={root} />,
    route: DISPATCH_TIMING_GET_ROUTES.ask,
  },
  {
    ...cases[0],
    drawn: undefined,
    reader: <CommentLink id={root} />,
    route: DISPATCH_TIMING_GET_ROUTES.comment,
  },
  {
    ...cases[2],
    drawn: undefined,
    reader: <MessageLink id={root} />,
    route: DISPATCH_TIMING_GET_ROUTES.issueMessage,
  },
];

// A document in the reading column reads its records through the page's reads, which hold them
// while its first wave mounts: a decision block's footer reads its ask's thread there, and a link
// reads the comment or the message it names. A press on that record's row sends the row's own read
// at the press, timed for the open, rather than wait on the page's reads, which then go without it.
for (const gathered of gatheredCases) {
  test(`a pressed ${gathered.kind} whose own read waits in a document's held reads sends that read itself, timed, and the document's reads go without it`, async () => {
    restores.push(movableReadingPaneWidth(1440).restore);
    serve(gathered.row);
    const visit = timedVisit();
    const read = threadRead(gathered);
    // A decision's column reads its block's readiness and, past the settle, its document: held.
    const held = [
      spyOn(api, "blockReadiness").mockImplementation(() => new Promise(() => {})),
      spyOn(api, "getArtifact").mockImplementation(() => new Promise(() => {})),
      spyOn(api, "getArtifactText").mockImplementation(() => new Promise(() => {})),
    ];
    restores.push(...held.map((mock) => () => mock.mockRestore()));
    const page = documentReads(gathered.reader);
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
    });
    const { unmount } = renderInbox("/?item=reply:not-opened", {
      beside: page.beside,
      client,
      main: true,
    });
    try {
      const id = `reply:${root}`;
      await waitFor(() => expect(rowIds()).toContain(id));
      expect(client.getQueryState(gathered.key)?.fetchStatus).toBe("fetching");
      expect(page.sent()).toEqual([]);
      expect(read.sent).toEqual([]);
      press(shortRow(id));
      const timing = visit.lastPress();
      if (timing?.name !== "dispatch.inbox.open") throw new Error("The open was not timed");
      expect(read.sent.map((request) => request.beforeCommit)).toEqual([true]);
      expect(read.reads[gathered.method]).toHaveBeenCalledWith(
        ...gathered.args,
        timing,
        expect.any(AbortSignal)
      );
      expect(read.sent[0]?.headers.get(DISPATCH_TIMING_HEADER)).toBe("1");
      expect(timing?.requestOut).toBe(gathered.route);
      await read.answer(gathered.drawn);
      expect(page.sent()).toEqual([]);
      expect(timing?.answeredRequestStart).toBe(timing?.requestStartedAt);
      expect(timing?.request?.fields).toMatchObject({
        request_id: "9d33c3e5-8b1e-470f-8043-1fa5f1babc57",
        request_route: gathered.route,
      });
      expect(client.getQueryData<object>(gathered.key)).toEqual(gathered.answer);
      page.letGo();
      await waitFor(() => expect(page.sent()).toEqual([["/api/v1/comments/linked-comment"]]));
      expect(read.sent).toHaveLength(1);
    } finally {
      unmount();
      client.clear();
      await page.gone();
    }
  });
}

// A decision block's footer reads its ask's thread in the page's held reads, under the key Done's
// card of that ask reads: a press on Done's row of the ask sends its own read, timed, as a Reply
// row's press does.
test("a pressed Done row whose ask's read waits in a document's held reads sends that read itself, timed, and the document's reads go without it", async () => {
  restores.push(movableReadingPaneWidth(1440).restore);
  serveDone(doneAnswers);
  const visit = timedVisit();
  const read = threadRead(doneRead);
  const page = documentReads(<DecisionFooter id={root} />);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
  const { unmount } = renderInbox("/?show=done&item=ask-other", {
    beside: page.beside,
    client,
    main: true,
  });
  try {
    await waitFor(() => expect(rowIds()).toContain(root));
    expect(client.getQueryState(["ask-thread", root])?.fetchStatus).toBe("fetching");
    expect(page.sent()).toEqual([]);
    press(shortRow(root));
    const timing = visit.lastPress();
    if (timing?.name !== "dispatch.inbox.open") throw new Error("The open was not timed");
    expect(read.sent.map((request) => request.beforeCommit)).toEqual([true]);
    expect(read.reads.getAsk).toHaveBeenCalledWith(root, timing, expect.any(AbortSignal));
    expect(timing.requestOut).toBe(DISPATCH_TIMING_GET_ROUTES.ask);
    await read.answer(doneCard);
    expect(page.sent()).toEqual([]);
    expect(timing.answeredRequestStart).toBe(timing.requestStartedAt);
    page.letGo();
    await waitFor(() => expect(page.sent()).toEqual([["/api/v1/comments/linked-comment"]]));
    expect(read.sent).toHaveLength(1);
  } finally {
    unmount();
    client.clear();
    await page.gone();
  }
});

const approvalId = "pressed-approval";

/** An approval request of the spec at version 4 and of its Verification document at version 2,
 *  listed after two questions. */
const approvalRows: readonly InboxRow[] = [
  inboxIssue("ask-first", "CORE-1", "First question?"),
  inboxIssue(approvalId, "CORE-3", "Approve spec.md (version 4) and verification.md (version 2)?", {
    approval: {
      artifact_id: "artifact-1",
      documents: [
        { artifact_id: "artifact-1", name: "spec.md", requested_version: 4, version: 4 },
        { artifact_id: "artifact-v", name: "verification.md", requested_version: 2, version: 2 },
      ],
      name: "spec.md",
      requested_version: 4,
      version: 4,
    },
    approval_artifact: { name: "spec.md", primary: true, project: "CORE", slug: "spec" },
    kind: "approval",
  }),
  inboxIssue("ask-other", "CORE-2", "Another question?"),
];

type RequestDocumentId = "artifact-1" | "artifact-v";

/** A document of the request, awaiting review at `version`. */
function awaitingDocument(id: RequestDocumentId, name: string, version: number): Artifact {
  const slug = name.replace(".", "-");
  return {
    approval: { carries_version: null, latest_version: version, state: "awaiting" },
    created_at: "2026-09-10T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id,
    issue_key: "CORE-3",
    kind: "doc",
    name,
    primary: id === "artifact-1",
    project: "CORE",
    ref_key: `CORE-3/${slug}`,
    session_id: null,
    slug,
    versions: [
      {
        authors: [{ id: "alice", kind: "user" }],
        created_at: "2026-09-10T00:00:00Z",
        named: false,
        number: version,
        summary: null,
      },
    ],
  };
}

const requestDocuments: Record<RequestDocumentId, Artifact> = {
  "artifact-1": awaitingDocument("artifact-1", "spec.md", 4),
  "artifact-v": awaitingDocument("artifact-v", "verification.md", 2),
};

/** Holds each document read until the row answers or refuses it, recording whether the request
 *  was the selection when sent. Every version read is recorded and never answered. */
function serveApproval(rows: readonly InboxRow[] = approvalRows) {
  const held = new Map<
    string,
    { resolve: (artifact: Artifact) => void; reject: (error: Error) => void }
  >();
  const artifacts: { beforeCommit: boolean; id: string }[] = [];
  const versions: string[] = [];
  const mocks = [
    spyOn(api, "getInbox").mockResolvedValue([...rows]),
    spyOn(api, "listMyReplies").mockResolvedValue({
      as_of: "2026-10-12T02:00:00Z",
      limit: 0,
      offset: 0,
      rows: [],
      total: 0,
    }),
    spyOn(api, "listAgents").mockResolvedValue([]),
    spyOn(api, "listAgentStates").mockImplementation(statesOf([])),
    mockAskReads(rows),
    mockIssueReads(),
    spyOn(api, "getArtifact").mockImplementation((id) => {
      artifacts.push({ beforeCommit: !selectedIds().includes(approvalId), id });
      const read = Promise.withResolvers<Artifact>();
      held.set(id, read);
      return read.promise;
    }),
    spyOn(api, "getArtifactVersion").mockImplementation((id, number) => {
      versions.push(`${id}@${number}`);
      return new Promise<never>(() => {});
    }),
  ];
  restores.push(...mocks.map((mock) => () => mock.mockRestore()));
  return {
    artifacts,
    versions,
    answer: (id: RequestDocumentId, artifact = requestDocuments[id]) =>
      act(async () => held.get(id)?.resolve(artifact)),
    refuse: (
      id: RequestDocumentId,
      error = new ApiError(403, { code: "FORBIDDEN", error: "Not yours." })
    ) => act(async () => held.get(id)?.reject(error)),
  };
}

const sentAtTheOpen = [
  { beforeCommit: true, id: "artifact-1" },
  { beforeCommit: true, id: "artifact-v" },
];

function documentLines(pane: HTMLElement): string[] {
  const list = within(pane).queryByRole("list", { name: "Documents of this request" });
  return list === null
    ? []
    : within(list)
        .getAllByRole("listitem")
        .map((item) => item.textContent ?? "");
}

test("a pressed approval request reads its documents before the selection commits and draws its controls as they answer, before the settle", async () => {
  restores.push(movableReadingPaneWidth(1440).restore);
  const reads = serveApproval();
  const { unmount, queryClient } = renderInbox("/?item=ask-first");
  try {
    await waitFor(() => expect(rowIds()).toContain(approvalId));
    // A request merely listed, or under the pointer, is not opened.
    await userEvent.setup().hover(shortRow(approvalId));
    expect(reads.artifacts).toEqual([]);
    jest.useFakeTimers();
    try {
      press(shortRow(approvalId));
      expect(reads.artifacts).toEqual(sentAtTheOpen);
      await reads.answer("artifact-1");
      await reads.answer("artifact-v");
      const pane = screen.getByTestId("inbox-pane");
      await onRealTurns(
        () => documentLines(pane).length === 2,
        "the request's documents with their states"
      );
      expect(documentLines(pane)).toEqual([
        "spec.md v4 · Awaiting approval",
        "verification.md v2 · Awaiting approval",
      ]);
      expect(within(pane).getByRole("button", { name: "Approve" })).toBeVisible();
      expect(within(pane).getByRole("button", { name: "Awaiting approval" })).toBeVisible();
      expect(within(pane).getByRole("button", { name: "Request changes" })).toBeVisible();
      // The clock has not moved: the column has not settled, so it has read no version.
      expect(reads.versions).toEqual([]);
      await tick(DOCUMENT_SETTLE_MS);
      expect(reads.versions).toEqual(["artifact-1@4"]);
    } finally {
      realClock();
    }
  } finally {
    unmount();
    queryClient.clear();
  }
});

test("a pressed approval request's open completes only once each document's read has answered, at the paint of its question drawn with its controls", async () => {
  restores.push(movableReadingPaneWidth(1440).restore);
  const reads = serveApproval();
  const visit = timedVisit();
  const { unmount, queryClient } = renderInbox("/?item=ask-first", { main: true });
  try {
    await waitFor(() => expect(rowIds()).toContain(approvalId));
    press(shortRow(approvalId));
    await waitFor(() => expect(selectedIds()).toEqual([approvalId]));
    const pane = screen.getByTestId("inbox-pane");
    const paintQuestion = async () => {
      const question = screen.getByTestId("pane-approval-question");
      await waitFor(() =>
        expect(
          question.querySelector(`[elementtiming^="inbox-open:"][elementtiming*=":${approvalId}:"]`)
        ).not.toBeNull()
      );
      const targets = [
        ...question.querySelectorAll<HTMLElement>(
          `[elementtiming^="inbox-open:"][elementtiming*=":${approvalId}:"]`
        ),
      ];
      screen.getByTestId("inbox-pane-scroller").getBoundingClientRect = () =>
        new DOMRect(0, 0, 400, 600);
      for (const element of [
        ...targets,
        ...question.querySelectorAll<HTMLElement>("[data-inbox-open-body]"),
      ]) {
        element.getBoundingClientRect = () => new DOMRect(0, 0, 200, 20);
      }
      const paintedAt = performance.now();
      act(() => visit.paint(targets.map((target) => elementPaint(target, paintedAt))));
    };
    await paintQuestion();
    expect(visit.mark).not.toHaveBeenCalled();

    await reads.answer("artifact-1");
    await within(pane).findByRole("button", { name: "Request changes" });
    await paintQuestion();
    // The Verification document's state is still unknown.
    expect(visit.mark).not.toHaveBeenCalled();

    await reads.answer("artifact-v");
    await waitFor(() =>
      expect(documentLines(pane)).toContain("verification.md v2 · Awaiting approval")
    );
    await paintQuestion();
    expect(visit.mark).toHaveBeenCalledTimes(1);
    expect(visit.mark).toHaveBeenCalledWith(
      "dispatch.inbox.open",
      expect.objectContaining({ render_source: "element" })
    );
  } finally {
    unmount();
    queryClient.clear();
  }
});

test("an approval's final fact read keeps the question's exact selection and focus and ends at the paint of its new control's label", async () => {
  restores.push(movableReadingPaneWidth(1440).restore);
  const reads = serveApproval(
    approvalRows.map((row) =>
      row.id === approvalId
        ? {
            ...row,
            question:
              "Approve **spec.md** at version 4?\n\n[Open the requirements](https://example.com/requirements)\n\nThe verification document is ready for review.",
          }
        : row
    )
  );
  const visit = timedVisit();
  const { unmount, queryClient } = renderInbox("/?item=ask-first", { main: true });
  const selection = document.getSelection();
  try {
    await waitFor(() => expect(rowIds()).toContain(approvalId));
    jest.useFakeTimers();
    try {
      press(shortRow(approvalId));
      await reads.answer("artifact-1");
      await onRealTurns(
        () =>
          screen.queryByTestId("pane-approval-question")?.querySelector("strong") instanceof
          HTMLElement,
        "the approval's formatted question"
      );
      const question = screen.getByTestId("pane-approval-question");
      const text = question.querySelector("strong")?.firstChild;
      if (!(text instanceof Text)) throw new Error("The question has no document name.");
      const link = within(question).getByRole("link", { name: "Open the requirements" });
      const words = question.textContent;
      const targets = () => [...question.querySelectorAll<HTMLElement>("[elementtiming]")];
      await onRealTurns(() => targets().length > 0, "the question's initial paint target");
      const before = targets();
      // A paint comes a frame after the press and after its holders were put in, so the held
      // clock moves on before the question paints.
      await tick(1);
      const earlierPaints = before.map((target) => elementPaint(target, performance.now()));
      act(() => {
        link.focus();
        selection?.setBaseAndExtent(text, 1, text, 5);
      });
      expect(selection?.toString()).toBe("pec.");

      await reads.answer("artifact-v");
      await onRealTurns(
        () =>
          documentLines(screen.getByTestId("inbox-pane"))[1]?.includes("Awaiting approval") ===
          true,
        "the final approval fact"
      );
      // The question is not drawn again for the controls: its holders keep their elements and
      // paints, and the label Approve draws when the facts complete is a new element of its own.
      const approveLabel = () =>
        screen
          .getByRole("button", { name: "Approve" })
          .querySelector<HTMLElement>(`[${INBOX_OPEN_TEXT_BOX_ATTRIBUTE}][elementtiming]`);
      await onRealTurns(() => approveLabel() !== null, "the Approve label's timed box");
      expect(targets()).toEqual(before);
      act(() => visit.paint(earlierPaints));
      expect(visit.mark).not.toHaveBeenCalled();
      // A native render time must follow the commit, even on the held performance clock.
      await tick(1);
      screen.getByTestId("inbox-pane-scroller").getBoundingClientRect = () =>
        new DOMRect(0, 0, 400, 600);
      const label = approveLabel();
      if (label === null) throw new Error("The Approve label lost its timed box.");
      for (const element of [
        ...targets(),
        label,
        ...question.querySelectorAll<HTMLElement>("[data-inbox-open-body]"),
      ]) {
        element.getBoundingClientRect = () => new DOMRect(0, 0, 200, 20);
      }
      const labelPaintedAt = performance.now();
      act(() => visit.paint([elementPaint(label, labelPaintedAt)]));
      const opened = visit.lastPress();
      if (opened === undefined) throw new Error("The approval's open was not timed.");
      expect(visit.mark).toHaveBeenCalledWith(
        "dispatch.inbox.open",
        expect.objectContaining({
          duration_ms: labelPaintedAt - opened.started,
          render_source: "element",
        })
      );
      expect(text.isConnected).toBe(true);
      expect(selection?.anchorNode).toBe(text);
      expect(selection?.anchorOffset).toBe(1);
      expect(selection?.focusNode).toBe(text);
      expect(selection?.focusOffset).toBe(5);
      expect(selection?.toString()).toBe("pec.");
      expect(question.textContent).toBe(words);
      expect(document.activeElement).toBe(link);
    } finally {
      realClock();
    }
  } finally {
    selection?.removeAllRanges();
    unmount();
    queryClient.clear();
  }
});

test("an approval request reached by j reads its documents at the key, and one passed reads no version", async () => {
  restores.push(movableReadingPaneWidth(1440).restore);
  const reads = serveApproval();
  const { unmount, queryClient } = renderInbox("/?item=ask-other");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-first", "ask-other", approvalId]));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-other"]));
    act(() => shortRow("ask-other").focus());
    jest.useFakeTimers();
    try {
      const user = userEvent.setup({ advanceTimers: (ms) => jest.advanceTimersByTime(ms) });
      await user.keyboard("j");
      await onRealTurns(() => selectedIds()[0] === approvalId, "the approval request selected");
      expect(reads.artifacts).toEqual(sentAtTheOpen);
      await user.keyboard("k");
      await onRealTurns(() => selectedIds()[0] === "ask-other", "the question before it selected");
      await tick(DOCUMENT_SETTLE_MS * 2);
      expect(reads.versions).toEqual([]);
    } finally {
      realClock();
    }
  } finally {
    unmount();
    queryClient.clear();
  }
});

/** An approval request `id` of issue `key` for the document `lead` and the documents `others`. */
function requestOf(
  id: string,
  key: string,
  lead: string,
  others: readonly string[] = []
): InboxRow {
  return inboxIssue(id, key, `Approve ${[lead, ...others].join(" and ")}?`, {
    approval: {
      artifact_id: lead,
      documents: [lead, ...others].map((artifact_id) => ({
        artifact_id,
        name: `${artifact_id}.md`,
        requested_version: 1,
        version: 1,
      })),
      name: `${lead}.md`,
      requested_version: 1,
      version: 1,
    },
    approval_artifact: { name: `${lead}.md`, primary: true, project: "CORE", slug: lead },
    kind: "approval",
  });
}

test("a run of arrow steps through approval requests reads each selected request's documents once, joins a read still out on the way back, and reads none for a hovered or merely listed request", async () => {
  restores.push(movableReadingPaneWidth(1440).restore);
  const reads = serveApproval([
    inboxIssue("ask-first", "CORE-1", "First question?"),
    requestOf("request-a", "CORE-2", "a-lead", ["a-other"]),
    requestOf("request-b", "CORE-3", "b-lead"),
    requestOf("request-c", "CORE-4", "c-lead"),
    requestOf("request-hovered", "CORE-5", "hovered-lead"),
    requestOf("request-listed", "CORE-6", "listed-lead"),
  ]);
  const { unmount, queryClient } = renderInbox("/?item=ask-first");
  try {
    await waitFor(() =>
      expect(rowIds()).toEqual([
        "ask-first",
        "request-a",
        "request-b",
        "request-c",
        "request-hovered",
        "request-listed",
      ])
    );
    await waitFor(() => expect(selectedIds()).toEqual(["ask-first"]));
    await userEvent.setup().hover(shortRow("request-hovered"));
    act(() => shortRow("ask-first").focus());
    jest.useFakeTimers();
    try {
      const user = userEvent.setup({ advanceTimers: (ms) => jest.advanceTimersByTime(ms) });
      const census: string[][] = [];
      for (const [key, selected] of [
        ["{ArrowDown}", "request-a"],
        ["{ArrowDown}", "request-b"],
        ["{ArrowDown}", "request-c"],
        ["{ArrowUp}", "request-b"],
      ] as const) {
        const before = reads.artifacts.length;
        await user.keyboard(key);
        await onRealTurns(() => selectedIds()[0] === selected, `${selected} selected`);
        census.push(reads.artifacts.slice(before).map(({ id }) => id));
      }
      expect(census, "the document reads each step sent, one step to a row").toEqual([
        ["a-lead", "a-other"],
        ["b-lead"],
        ["c-lead"],
        [],
      ]);
      expect(
        reads.artifacts.map(({ id }) => id),
        "every document read of the run: the way back joins the read still out, and the hovered and the merely listed request are read by none"
      ).toEqual(["a-lead", "a-other", "b-lead", "c-lead"]);
      // No step has stood still for the column to settle, so no request read a version.
      expect(reads.versions).toEqual([]);
    } finally {
      realClock();
    }
  } finally {
    unmount();
    queryClient.clear();
  }
});

async function paintApprovalResult(
  pane: HTMLElement,
  paint: (entries: readonly Partial<ElementPaint>[]) => void
) {
  const result =
    within(pane).queryByTestId(`ask-${approvalId}`) ??
    within(pane).getByTestId("pane-approval-question");
  await onRealTurns(
    () => result.querySelector("[elementtiming]") !== null,
    "the applicable approval result's paint target"
  );
  await tick(1);
  const targets = [...result.querySelectorAll<HTMLElement>("[elementtiming]")];
  screen.getByTestId("inbox-pane-scroller").getBoundingClientRect = () =>
    new DOMRect(0, 0, 400, 600);
  for (const element of [
    result,
    ...targets,
    ...result.querySelectorAll<HTMLElement>("[data-inbox-open-body]"),
  ]) {
    element.getBoundingClientRect = () => new DOMRect(0, 0, 200, 20);
  }
  const paintedAt = performance.now();
  act(() => paint(targets.map((target) => elementPaint(target, paintedAt))));
  return result;
}

for (const failure of ["lead", "nonlead"] as const) {
  test(`an approval's ${failure} failure waits through pending reads and retries, then completes its terminal base result without resetting the press or bound`, async () => {
    restores.push(movableReadingPaneWidth(1440).restore);
    for (const [attempts, afterBound] of [
      [1, false],
      [2, false],
      [3, false],
      [2, true],
    ] as const) {
      const restoreFrom = restores.length;
      const reads = serveApproval();
      const visit = timedVisit();
      const client = new QueryClient({
        defaultOptions: { queries: { retry: queryRetry, retryDelay: 100, staleTime: 30_000 } },
      });
      const { unmount } = renderInbox("/?item=ask-first", { client, main: true });
      try {
        await waitFor(() => expect(rowIds()).toContain(approvalId));
        jest.useFakeTimers();
        try {
          press(shortRow(approvalId));
          const original = visit.lastPress();
          if (original?.name !== "dispatch.inbox.open") throw new Error("No approval open.");
          expect(reads.artifacts).toEqual(sentAtTheOpen);
          const failedId = failure === "lead" ? "artifact-1" : "artifact-v";
          if (failure === "nonlead") {
            await reads.answer("artifact-1", {
              ...requestDocuments["artifact-1"],
              approval: {
                carries_version: null,
                latest_version: 4,
                state: "approved",
                version: 4,
              },
            });
          }
          const pane = screen.getByTestId("inbox-pane");
          await paintApprovalResult(pane, visit.paint);
          expect(visit.mark).not.toHaveBeenCalled();
          for (let attempt = 1; attempt < attempts; attempt++) {
            await reads.refuse(
              failedId,
              new ApiError(500, { code: "INTERNAL", error: "Try again." })
            );
            expect(client.getQueryState(["artifact", failedId])?.fetchStatus).toBe("fetching");
            await paintApprovalResult(pane, visit.paint);
            expect(visit.mark).not.toHaveBeenCalled();
            await tick(100);
            expect(reads.artifacts.filter(({ id }) => id === failedId)).toHaveLength(attempt + 1);
            await paintApprovalResult(pane, visit.paint);
            expect(visit.mark).not.toHaveBeenCalled();
          }
          if (afterBound) {
            await tick(PRESS_LIMIT_MS);
            expect(visit.mark).toHaveBeenCalledTimes(1);
            expect(visit.mark).toHaveBeenCalledWith(
              "dispatch.inbox.open",
              expect.objectContaining({ over_bound_ms: PRESS_LIMIT_MS })
            );
          }
          await reads.refuse(
            failedId,
            attempts === 3
              ? new ApiError(500, { code: "INTERNAL", error: "Still unavailable." })
              : new ApiError(410, { code: "ARTIFACT_DELETED", error: "Document removed." })
          );
          await onRealTurns(
            () => client.getQueryState(["artifact", failedId])?.status === "error",
            "the terminal document refusal"
          );
          expect(client.getQueryState(["artifact", failedId])?.fetchStatus).toBe("idle");
          if (failure === "lead") {
            await onRealTurns(
              () => within(pane).queryByTestId(`ask-${approvalId}`) !== null,
              "the lead failure's question card"
            );
            expect(within(pane).queryByRole("button", { name: "Request changes" })).toBeNull();
          } else {
            expect(documentLines(pane)).toEqual(["spec.md v4 · Approved", "verification.md v2"]);
            expect(within(pane).getByRole("button", { name: "Approve" })).toBeVisible();
            expect(within(pane).queryByTestId(`ask-${approvalId}`)).toBeNull();
          }
          let result: HTMLElement;
          if (afterBound) {
            // The press and its watch ended at the bound: the result completes as a live update,
            // and the open sends no second mark for it.
            result =
              within(pane).queryByTestId(`ask-${approvalId}`) ??
              within(pane).getByTestId("pane-approval-question");
            await tick(1);
          } else {
            result = await paintApprovalResult(pane, visit.paint);
          }
          expect(visit.mark).toHaveBeenCalledTimes(1);
          if (!afterBound) {
            expect(visit.mark).toHaveBeenCalledWith(
              "dispatch.inbox.open",
              expect.objectContaining({ render_source: "element" })
            );
            if (attempts < 3) expect(reads.versions).toEqual([]);
          }
          expect(visit.lastPress()).toBe(original);
          await tick(DOCUMENT_SETTLE_MS * 2);
          expect(reads.artifacts.filter(({ id }) => id === failedId)).toHaveLength(attempts);
          expect(
            within(pane).queryByTestId(`ask-${approvalId}`) ??
              within(pane).getByTestId("pane-approval-question")
          ).toBe(result);
          await tick(PRESS_LIMIT_MS);
          expect(visit.mark).toHaveBeenCalledTimes(1);
        } finally {
          realClock();
        }
      } finally {
        unmount();
        client.clear();
        for (const restore of restores.splice(restoreFrom).reverse()) restore();
      }
    }
  });
}

/** A j or a k the reader pressed: a trusted key, which starts a timed open (`beginNamedPress`). */
function readerStep(key: "j" | "k"): void {
  const event = new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key });
  Object.defineProperty(event, "isTrusted", { value: true });
  document.body.dispatchEvent(event);
}

/** Holds each task the page posts (`scheduler.postTask`) until the row runs it: beside the list a
 *  key switches the pane in such a task (`PaneSelection.paneId`). `land` runs the newest, which
 *  lands the pane of the row the keys selected last, and drops the rest. */
function holdPostedTasks(): { land: () => void } {
  const saved = Object.getOwnPropertyDescriptor(window, "scheduler");
  const posted: (() => void)[] = [];
  Object.defineProperty(window, "scheduler", {
    configurable: true,
    value: {
      postTask: (run: () => void) => {
        posted.push(run);
        return Promise.resolve();
      },
    },
  });
  restores.push(() => {
    if (saved === undefined) {
      Reflect.deleteProperty(window, "scheduler");
    } else {
      Object.defineProperty(window, "scheduler", saved);
    }
  });
  return {
    land: () =>
      act(() => {
        const landing = posted.at(-1);
        posted.length = 0;
        landing?.();
      }),
  };
}

/** Reports the paint of the reading column's result of `threadId` through `paint`, as the
 *  browser's element timing reports it, once the column has drawn the result's tagged holders,
 *  each in view. */
async function paintResult(
  threadId: string,
  paint: (entries: readonly Partial<ElementPaint>[]) => void
): Promise<void> {
  const targets = await waitFor(() => {
    const drawn = [
      ...document.querySelectorAll<HTMLElement>(
        `[elementtiming^="inbox-open:"][elementtiming*=":${threadId}:"]`
      ),
    ];
    expect(drawn.length).toBeGreaterThan(0);
    return drawn;
  });
  screen.getByTestId("inbox-pane-scroller").getBoundingClientRect = () =>
    new DOMRect(0, 0, 400, 600);
  for (const target of targets) {
    target.getBoundingClientRect = () => new DOMRect(0, 0, 200, 20);
    const body = target.closest<HTMLElement>("[data-inbox-open-body]");
    if (body !== null) body.getBoundingClientRect = () => new DOMRect(0, 0, 200, 20);
  }
  paint(targets.map((target) => elementPaint(target, performance.now())));
}

// A burst of j beside the list moves the highlight at each key and switches the pane only for the
// row it settles on. Each key starts the open of the row it selects; the row the burst steps past
// never draws its pane, so its open ends when the next key supersedes it, with no mark and no
// missed paint, and the settled row's open ends at the paint of its own pane.
//
// Control: the open keyed on the pane (useInboxOpenTiming given paneSelection.paneId as the
// selection) drops the settled row's open before its pane draws, and the row fails on its mark.
test("a column j burst ends one open, at the settled row's paint, and none for the row it stepped past", async () => {
  restores.push(movableReadingPaneWidth(1440).restore);
  serve(cases[0].row);
  const visit = timedVisit();
  const reads = spyOn(api, "getComment").mockImplementation(async (id) => ({
    comment: { ...comment, body: `The words of ${id}.`, id },
    replies: [],
  }));
  restores.push(() => reads.mockRestore());
  const tasks = holdPostedTasks();
  const { unmount, queryClient } = renderInbox("/?item=reply:also-not-opened", { main: true });
  try {
    await screen.findByText("The words of also-not-opened.");
    for (const expected of ["reply:not-opened", `reply:${root}`]) {
      act(() => {
        flushSync(() => readerStep("j"));
      });
      expect(selectedIds()).toEqual([expected]);
    }
    const [stepped, settled] = visit.begin.mock.results.map(
      (result) => result.value as timings.NamedPress | undefined
    );
    expect(visit.begin).toHaveBeenCalledTimes(2);
    expect(stepped).toBeDefined();
    expect(settled).toBeDefined();
    tasks.land();
    await screen.findByText(`The words of ${root}.`);
    expect(screen.queryByText("The words of not-opened.")).toBeNull();
    await paintResult(root, visit.paint);
    expect(visit.mark).toHaveBeenCalledTimes(1);
    expect(visit.mark).toHaveBeenCalledWith(
      "dispatch.inbox.open",
      expect.objectContaining({ render_source: "element" })
    );
    expect(stepped?.marked).toBeUndefined();
    expect(settled?.marked).toBe(true);
  } finally {
    unmount();
    queryClient.clear();
  }
});

// Beside the list, a j while the column has picked no row (its asks drawn, its thread read still
// out) selects the first row, and the pane of that row draws only when the key's posted task lands
// it (`PaneSelection.paneId`), so the key's commit holds no pane at all. The open stays the
// selected row's until its pane draws, and ends at that pane's paint. A cold load reads the asks
// with the threads in one request, so the asks stand drawn from an earlier read
// (`asksReadBefore`: Done, which reads the asks and not the threads, then the list) while the
// first thread read is out.
//
// Control: the open dropped wherever no pane is drawn (useInboxOpenTiming's
// `paneRef.current === null` alone, without `drawnId === selectedId`) ends it in the key's commit,
// and the row finds no mark.
test("a column j that picks the first row while no pane is drawn ends its open at that row's paint", async () => {
  restores.push(movableReadingPaneWidth(1440).restore);
  const asks = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const threads = holdThreadsRead();
  const mocks = [
    spyOn(api, "getInbox").mockResolvedValue(asks),
    mockAskReads(asks),
    spyOn(api, "listAgents").mockResolvedValue([]),
    spyOn(api, "listAgentStates").mockImplementation(statesOf([])),
    mockIssueReads(),
  ];
  restores.push(threads.restore, ...mocks.map((mock) => () => mock.mockRestore()));
  const visit = timedVisit();
  const tasks = holdPostedTasks();
  const { unmount, queryClient } = renderInbox("/", { asksReadBefore: asks, main: true });
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    expect(selectedIds()).toEqual([]);
    act(() => {
      flushSync(() => readerStep("j"));
    });
    expect(selectedIds()).toEqual(["ask-a"]);
    expect(screen.queryByTestId("inbox-pane")).toBeNull();
    expect(visit.begin).toHaveBeenCalledTimes(1);
    const opened = visit.lastPress();
    expect(opened).toBeDefined();
    tasks.land();
    await paintResult("ask-a", visit.paint);
    expect(visit.mark).toHaveBeenCalledTimes(1);
    expect(visit.mark).toHaveBeenCalledWith(
      "dispatch.inbox.open",
      expect.objectContaining({ render_source: "element" })
    );
    expect(opened?.marked).toBe(true);
  } finally {
    unmount();
    queryClient.clear();
  }
});

/** A thread's read held until the row answers it: the thread it reads, the press it was sent for,
 *  and the signal that aborts its request. */
interface HeldRead {
  readonly answer: () => void;
  readonly id: string;
  readonly press: timings.NamedPress | undefined;
  readonly signal: AbortSignal | undefined;
}

/** A read of thread `id`, held in `held` until the row answers it with `answer`. */
function holdRead<T>(
  held: HeldRead[],
  id: string,
  press: timings.NamedPress | undefined,
  signal: AbortSignal | undefined,
  answer: T
): Promise<T> {
  const read = Promise.withResolvers<T>();
  held.push({ answer: () => read.resolve(answer), id, press, signal });
  return read.promise;
}

/** What the column draws of thread `id` once its read answers. */
const wordsOf = (id: string) => `The words of ${id}.`;

/** Each kind of row whose own read the key that selects it sends: its row of thread `id`, that
 *  row's ID in the list, and the spy holding each read of its thread (`holdRead`). */
const steppedKinds = [
  {
    hold: (held: HeldRead[]) =>
      spyOn(api, "getComment").mockImplementation((id, press, signal) =>
        holdRead(held, id, press, signal, {
          comment: { ...comment, body: wordsOf(id), id },
          replies: [],
        })
      ),
    kind: "comment thread",
    listed: (id: string) => `reply:${id}`,
    row: (id: string): MyReplyRow => replyRow(id),
  },
  {
    hold: (held: HeldRead[]) =>
      spyOn(api, "getMessage").mockImplementation((_key, id, press, signal) =>
        holdRead(held, id, press, signal, {
          message: { ...message, body: wordsOf(id), id },
          replies: [],
        })
      ),
    kind: "issue message",
    listed: (id: string) => `reply:${id}`,
    row: (id: string): MyReplyRow => replyRow(id, { kind: "message" }),
  },
  {
    hold: (held: HeldRead[]) =>
      spyOn(api, "getAsk").mockImplementation((id, press, signal) =>
        holdRead(
          held,
          id,
          press,
          signal,
          askRead(answeredAsk({ id, options: [], question: wordsOf(id) }))
        )
      ),
    kind: "question's thread",
    listed: (id: string) => `reply:${id}`,
    row: (id: string): MyReplyRow => replyRow(id, { ask_type: "question", kind: "ask" }),
  },
  {
    // A read by the conversation's root, which the thread makes only where the list's answer
    // leaves that root out, answers at once.
    hold: (held: HeldRead[]) =>
      spyOn(api, "listAgentMessages").mockImplementation((session, press, root, signal) => {
        const answer = [
          {
            message: {
              ...message,
              body: wordsOf(session),
              id: session,
              issue_key: null,
              target: `session:${session}`,
            },
            replies: [],
            unread: false,
          },
        ];
        return root === undefined
          ? holdRead(held, session, press, signal, answer)
          : Promise.resolve(answer);
      }),
    kind: "Agent conversation",
    listed: (id: string) => `agent:${id}`,
    row: (id: string): MyReplyRow =>
      agentRow(id, {
        ref: `/agents/${id}/live`,
        session: { id, name: `Session ${id}` },
        unread_reply_ids: [],
      }),
  },
];

// A j burst beside the list sends each row's own read at the key that selects it, and draws the
// pane only of the row it settles on. Nothing observes the read of a row the burst steps past, so
// the key that leaves that row cancels its read, which aborts its request (`cancelLeftRowRead`);
// the read of the row the burst starts from goes on, since its pane, still drawn, observes it.
// The settled row's read answers, and its open ends at its paint. A k back to a stepped-past row
// finds its read cancelled, sends it again, timed for the return, and that open ends at its own
// paint.
//
// Control: startOpen cancelling no read of the row it leaves leaves both stepped-past requests
// unaborted, and the row fails on their signals. cancelLeftRowRead cancelling a read a view
// observes aborts the start row's read under its drawn pane, and the row fails on that signal.
for (const stepped of steppedKinds) {
  test(`a column j burst over ${stepped.kind}s aborts the reads of the rows it steps past, and a k back to one reads it again and ends at its paint`, async () => {
    restores.push(movableReadingPaneWidth(1440).restore);
    const ids = ["thread-1", "thread-2", "thread-3", "thread-4"];
    serveRows(ids.map((id) => stepped.row(id)));
    const visit = timedVisit();
    const held: HeldRead[] = [];
    const reads = stepped.hold(held);
    restores.push(() => reads.mockRestore());
    const answer = async (id: string) => {
      const newest = held.filter((read) => read.id === id).at(-1);
      await act(async () => newest?.answer());
      await screen.findAllByText(wordsOf(id));
    };
    const aborted = (id: string) =>
      held.filter((read) => read.id === id).map((read) => read.signal?.aborted);
    const tasks = holdPostedTasks();
    const { unmount, queryClient } = renderInbox(`/?item=${stepped.listed("thread-1")}`, {
      main: true,
    });
    try {
      await waitFor(() => expect(rowIds()).toEqual(ids.map((id) => stepped.listed(id))));
      await waitFor(() => expect(aborted("thread-1")).toEqual([false]));
      for (const id of ["thread-2", "thread-3", "thread-4"]) {
        act(() => {
          flushSync(() => readerStep("j"));
        });
        expect(selectedIds()).toEqual([stepped.listed(id)]);
      }
      expect(visit.begin).toHaveBeenCalledTimes(3);
      const landed = visit.lastPress();
      expect(ids.map((id) => aborted(id))).toEqual([[false], [true], [true], [false]]);
      tasks.land();
      await answer("thread-4");
      await paintResult("thread-4", visit.paint);
      expect(visit.mark).toHaveBeenCalledTimes(1);
      expect(landed?.marked).toBe(true);

      act(() => {
        flushSync(() => readerStep("k"));
      });
      expect(selectedIds()).toEqual([stepped.listed("thread-3")]);
      expect(visit.begin).toHaveBeenCalledTimes(4);
      const returned = visit.lastPress();
      expect(aborted("thread-3")).toEqual([true, false]);
      expect(held.filter((read) => read.id === "thread-3").at(-1)?.press).toBe(returned);
      tasks.land();
      await answer("thread-3");
      await paintResult("thread-3", visit.paint);
      expect(visit.mark).toHaveBeenCalledTimes(2);
      expect(visit.mark).toHaveBeenLastCalledWith(
        "dispatch.inbox.open",
        expect.objectContaining({ render_source: "element" })
      );
      expect(returned?.marked).toBe(true);
    } finally {
      unmount();
      queryClient.clear();
    }
  });
}

// A decision question comes with its facts in its row, so the key that selects it sends its
// document's issue read and its block's readiness read, the open's own (`startInboxRowRead`). A
// j past it before its pane draws aborts both, and a k back sends both again, the readiness read
// timed for the return.
//
// Control: startOpen cancelling no read of the row it leaves leaves both requests unaborted, and
// the row fails on their signals.
test("a column j past a decision question aborts its issue and readiness reads, and a k back sends both again, timed for the return", async () => {
  restores.push(movableReadingPaneWidth(1440).restore);
  const asks = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    issueAsk({
      block_artifact: { id: "artifact-8", primary: true, slug: "spec" },
      block_id: "ship_it",
      id: "ask-b",
      issue: { assignee: "alice", key: "CORE-8", title: "Ship it" },
      issue_key: "CORE-8",
    }),
    inboxIssue("ask-c", "CORE-3", "Which release?"),
  ];
  serveRows([], asks);
  const issues = api.getIssue as Mock<typeof api.getIssue>;
  issues.mockImplementation((key) =>
    key === "CORE-8"
      ? new Promise(() => {})
      : Promise.resolve({ closed_at: null } as unknown as IssueDetails)
  );
  const readiness = spyOn(api, "blockReadiness").mockImplementation(() => new Promise(() => {}));
  const artifact = spyOn(api, "getArtifact").mockImplementation(() => new Promise(() => {}));
  restores.push(
    () => readiness.mockRestore(),
    () => artifact.mockRestore()
  );
  const sent = () => ({
    issue: issues.mock.calls
      .filter(([key]) => key === "CORE-8")
      .map(([, signal]) => signal?.aborted),
    readiness: readiness.mock.calls.map((args) => args[4]?.aborted),
  });
  const visit = timedVisit();
  holdPostedTasks();
  const { unmount, queryClient } = renderInbox("/?item=ask-a", { main: true });
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c"]));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    act(() => {
      flushSync(() => readerStep("j"));
    });
    expect(selectedIds()).toEqual(["ask-b"]);
    expect(sent()).toEqual({ issue: [false], readiness: [false] });
    expect(readiness.mock.calls[0]?.[5]).toBe(visit.lastPress());
    act(() => {
      flushSync(() => readerStep("j"));
    });
    expect(selectedIds()).toEqual(["ask-c"]);
    expect(sent()).toEqual({ issue: [true], readiness: [true] });
    act(() => {
      flushSync(() => readerStep("k"));
    });
    expect(selectedIds()).toEqual(["ask-b"]);
    expect(sent()).toEqual({ issue: [true, false], readiness: [true, false] });
    expect(readiness.mock.calls[1]?.[5]).toBe(visit.lastPress());
  } finally {
    unmount();
    queryClient.clear();
  }
});

// A decision block's Reply row reads its ask at the key that selects it, and an answer that comes
// while the row is still selected sends its document's issue and readiness reads
// (`startInboxRowRead`). A j past the row before its pane draws aborts both, found from the ask's
// cached answer.
//
// Control: startOpen cancelling no read of the row it leaves leaves both requests unaborted, and
// the row fails on their signals.
test("a column j past a decision's Reply row whose ask answered while it was selected aborts the issue and readiness reads that answer sent", async () => {
  restores.push(movableReadingPaneWidth(1440).restore);
  const decision = serveDecision(() =>
    serveRows([replyRow("a-first"), decisionRow, replyRow("z-last")])
  );
  const issues = api.getIssue as Mock<typeof api.getIssue>;
  issues.mockImplementation((key) =>
    key === "CORE-7"
      ? new Promise(() => {})
      : Promise.resolve({ closed_at: null } as unknown as IssueDetails)
  );
  const comments = spyOn(api, "getComment").mockImplementation(async (id) => ({
    comment: { ...comment, body: wordsOf(id), id },
    replies: [],
  }));
  restores.push(() => comments.mockRestore());
  const sent = () => ({
    issue: issues.mock.calls
      .filter(([key]) => key === "CORE-7")
      .map(([, signal]) => signal?.aborted),
    readiness: decision.reads.readiness.mock.calls.map((args) => args[4]?.aborted),
  });
  timedVisit();
  holdPostedTasks();
  const { unmount, queryClient } = renderInbox("/?item=reply:a-first", { main: true });
  try {
    const id = `reply:${decisionRoot}`;
    await waitFor(() => expect(rowIds()).toEqual(["reply:a-first", id, "reply:z-last"]));
    await screen.findByText(wordsOf("a-first"));
    act(() => {
      flushSync(() => readerStep("j"));
    });
    expect(selectedIds()).toEqual([id]);
    await decision.answer();
    expect(sent()).toEqual({ issue: [false], readiness: [false] });
    act(() => {
      flushSync(() => readerStep("j"));
    });
    expect(selectedIds()).toEqual(["reply:z-last"]);
    expect(sent()).toEqual({ issue: [true], readiness: [true] });
  } finally {
    unmount();
    queryClient.clear();
  }
});

// A view of a row's thread can send that thread's read with no signal, an ask card's own thread
// read (`askThreadQuery`) among them, and leave it out with no view observing it. A press on that
// row joins that read rather than send its own, and the key that leaves the row cancels only a
// read a press sent (`cancelLeftRowRead`), so this one answers into the cache.
//
// Control: cancelLeftRowRead cancelling any read out under the row's key, whoever sent it, puts
// the query back as it stood before that read, and the answer that then comes is dropped.
test("a column j past a row whose read another view sent with no signal leaves that read to answer into the cache", async () => {
  restores.push(movableReadingPaneWidth(1440).restore);
  const ids = ["thread-1", "thread-2", "thread-3"];
  serveRows(ids.map((id) => replyRow(id, { ask_type: "question", kind: "ask" })));
  const held: HeldRead[] = [];
  const reads = spyOn(api, "getAsk").mockImplementation((id, press, signal) =>
    holdRead(
      held,
      id,
      press,
      signal,
      askRead(answeredAsk({ id, options: [], question: wordsOf(id) }))
    )
  );
  restores.push(() => reads.mockRestore());
  const elsewhere = askThreadQuery("thread-2");
  timedVisit();
  holdPostedTasks();
  const { unmount, queryClient } = renderInbox("/?item=reply:thread-1", { main: true });
  try {
    await waitFor(() => expect(rowIds()).toEqual(ids.map((id) => `reply:${id}`)));
    act(() => {
      void queryClient.prefetchQuery(elsewhere);
    });
    const sentElsewhere = () => held.filter((read) => read.id === "thread-2");
    expect(sentElsewhere().map((read) => read.signal)).toEqual([undefined]);
    for (const id of ["thread-2", "thread-3"]) {
      act(() => {
        flushSync(() => readerStep("j"));
      });
      expect(selectedIds()).toEqual([`reply:${id}`]);
    }
    expect(sentElsewhere()).toHaveLength(1);
    expect(queryClient.getQueryState(elsewhere.queryKey)?.fetchStatus).toBe("fetching");
    await act(async () => sentElsewhere()[0]?.answer());
    expect(queryClient.getQueryData(elsewhere.queryKey)?.ask.id).toBe("thread-2");
  } finally {
    unmount();
    queryClient.clear();
  }
});

// Two decision questions of one document share their issue's read, and the press on each sends
// it. A j from the one to the other leaves that read running for the row it lands on
// (`cancelLeftRowRead`), so the issue is read once, and the landing open ends at the paint of its
// early form; the readiness read of the block it leaves, which the landing row does not read, is
// aborted.
//
// Control: cancelLeftRowRead skipping no read of the landing row reverts the shared issue read
// and the landing press sends it again, and the row fails on two reads of the issue.
test("a column j from one decision question to another of the same issue keeps their shared issue read running, reads the issue once, and ends the landing open at its paint", async () => {
  restores.push(movableReadingPaneWidth(1440).restore);
  const decision = (id: string, block: string) =>
    issueAsk({
      block_artifact: { id: "artifact-7", primary: true, slug: "spec" },
      block_id: block,
      id,
      issue: { assignee: "alice", key: "CORE-7", title: "Ship it" },
      issue_key: "CORE-7",
      options: [{ description: "Release it", label: "Ship" }, { label: "Hold" }],
      question: "Ship behind a flag?",
    });
  serveRows(
    [],
    [
      inboxIssue("ask-a", "CORE-1", "Which approach?"),
      decision("ask-b", "hold_it"),
      decision("ask-c", "ship_it"),
    ]
  );
  const issue = Promise.withResolvers<IssueDetails>();
  const issues = api.getIssue as Mock<typeof api.getIssue>;
  issues.mockImplementation((key) =>
    key === "CORE-7"
      ? issue.promise
      : Promise.resolve({ closed_at: null } as unknown as IssueDetails)
  );
  const issueReads = () => issues.mock.calls.filter(([key]) => key === "CORE-7").length;
  const node = loadedEngine()?.parse(SHIP_IT_BLOCK)?.firstChild;
  if (node?.type.name !== "ask") throw new Error("the engine parsed no decision block");
  const readiness = Promise.withResolvers<BlockReadiness>();
  const readinessReads = spyOn(api, "blockReadiness").mockImplementation((_artifact, block) =>
    block === "ship_it" ? readiness.promise : new Promise(() => {})
  );
  const artifact = spyOn(api, "getArtifact").mockImplementation(() => new Promise(() => {}));
  restores.push(
    () => readinessReads.mockRestore(),
    () => artifact.mockRestore()
  );
  const visit = timedVisit();
  const tasks = holdPostedTasks();
  const { unmount, queryClient } = renderInbox("/?item=ask-a", { main: true });
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c"]));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    // The column builds the document instead of the early form where the decision's reads stay
    // out past the open's target, and beside one drawn once the selection settles: on the fake
    // clock neither timer comes.
    jest.useFakeTimers();
    try {
      for (const id of ["ask-b", "ask-c"]) {
        act(() => {
          flushSync(() => readerStep("j"));
        });
        expect(selectedIds()).toEqual([id]);
      }
      const landed = visit.lastPress();
      expect(issueReads()).toBe(1);
      expect(queryClient.getQueryState(issueQuery("CORE-7").queryKey)?.fetchStatus).toBe(
        "fetching"
      );
      expect(
        readinessReads.mock.calls.map(([, block, , , signal]) => [block, signal?.aborted])
      ).toEqual([
        ["hold_it", true],
        ["ship_it", false],
      ]);
      tasks.land();
      await act(async () => {
        issue.resolve({ closed_at: null } as unknown as IssueDetails);
        readiness.resolve({
          admission: { state: "writable" },
          ask: null,
          document: `sha256:${"a".repeat(64)}`,
          node: node.toJSON(),
        });
      });
      const tagged = `[elementtiming^="inbox-open:"][elementtiming*=":ask-c:"]`;
      const drawn = () => {
        const early = document.querySelector(`[data-inbox-pane-early] [data-inbox-decision]`);
        return early === null ? [] : [...early.querySelectorAll<HTMLElement>(tagged)];
      };
      await onRealTurns(() => drawn().length > 0, "the landing decision's early form, tagged");
      const targets = drawn();
      screen.getByTestId("inbox-pane-scroller").getBoundingClientRect = () =>
        new DOMRect(0, 0, 400, 600);
      for (const element of [
        ...targets,
        ...document.querySelectorAll<HTMLElement>("[data-inbox-open-body]"),
      ]) {
        element.getBoundingClientRect = () => new DOMRect(0, 0, 200, 20);
      }
      await tick(1);
      const paintedAt = performance.now();
      act(() => visit.paint(targets.map((target) => elementPaint(target, paintedAt))));
      expect(visit.mark).toHaveBeenCalledTimes(1);
      expect(visit.mark).toHaveBeenCalledWith(
        "dispatch.inbox.open",
        expect.objectContaining({ render_source: "element" })
      );
      expect(landed?.marked).toBe(true);
      expect(issueReads()).toBe(1);
    } finally {
      realClock();
    }
  } finally {
    unmount();
    queryClient.clear();
  }
});
