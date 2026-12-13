import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import {
  DISPATCH_TIMING_HEADER,
  DISPATCH_TIMING_ID_HEADER,
} from "@legion/contracts/dispatch-api-limits";
import { QueryClient, type QueryObserverOptions } from "@tanstack/react-query";
import { act, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { inABrowser } from "../../__tests__/app-query-client";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { elementPaint, elementTimingObserver, spyOnRum } from "../../__tests__/first-screen-timing";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { statesOf } from "../../__tests__/registry-states";
import { api, createApiClient } from "../../api/client";
import { agentMessageReadOrder } from "../../api/queries";
import type { Comment, Message, MyReplyRow } from "../../api/types";
import * as timings from "../../lib/browser-timings";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { plannerAgentRow, replyRow } from "../threads/replies-fixture";
import { answeredAsk, thread as askRead } from "./ask-card-fixture";
import { installInboxApiMocks } from "./inbox-fixture";
import {
  mockIssueReads,
  movableReadingPaneWidth,
  renderInbox,
  rowIds,
  selectedIds,
  shortRow,
} from "./inbox-page-fixture";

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

function serve(row: MyReplyRow) {
  const rows = [replyRow("not-opened"), row, replyRow("also-not-opened")];
  const mocks = [
    spyOn(api, "getInbox").mockResolvedValue([]),
    spyOn(api, "listMyReplies").mockResolvedValue({
      as_of: "2026-10-12T02:00:00Z",
      limit: 0,
      offset: 0,
      rows,
      total: rows.length,
    }),
    spyOn(api, "listAgents").mockResolvedValue([]),
    spyOn(api, "listAgentStates").mockImplementation(statesOf([])),
    mockIssueReads(),
  ];
  restores.push(...mocks.map((mock) => () => mock.mockRestore()));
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

function press(row: HTMLElement) {
  const event = new MouseEvent("click", { bubbles: true, cancelable: true, button: 0 });
  Object.defineProperty(event, "isTrusted", { value: true });
  act(() => row.dispatchEvent(event));
}

function threadRead(row: ReadCase, refusals = 0) {
  const response = Promise.withResolvers<Response>();
  const sent: { beforeCommit: boolean; headers: Headers }[] = [];
  const transport = createApiClient(async (url, init) => {
    if (!String(url).includes(row.path)) {
      return Response.json({ code: "NOT_FOUND", error: "Not this row's thread." }, { status: 404 });
    }
    sent.push({
      beforeCommit: !selectedIds().some((id) => id.endsWith(`:${root}`)),
      headers: new Headers(init?.headers),
    });
    if (sent.length <= refusals) {
      return Response.json({ code: "INTERNAL", error: "Refused." }, { status: 500 });
    }
    return response.promise;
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
    answer: async () => {
      await act(async () =>
        response.resolve(
          Response.json(row.answer, {
            headers: { [DISPATCH_TIMING_ID_HEADER]: "9d33c3e5-8b1e-470f-8043-1fa5f1babc57" },
          })
        )
      );
      await screen.findByText(row.words);
    },
    refuse: async () => {
      await act(async () =>
        response.resolve(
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
        expect(read.reads[row.method]).toHaveBeenCalledWith(...row.args, timing);
        expect(read.sent[0]?.headers.get(DISPATCH_TIMING_HEADER)).toBe("1");
        expect(timing?.requestStartedAt).toBeDefined();
        await waitFor(() => expect(selectedIds()).toEqual([id]));
        await read.answer();
        expect(client.getQueryData<object>(row.key)).toEqual(row.answer);
        expect(read.sent).toHaveLength(1);
        if (row.method === "listAgentMessages") {
          expect(agentMessageReadOrder(client, row.key).answered).toBeGreaterThan(0);
        }
        expect(drawing).toHaveBeenCalledWith(
          timing,
          expect.any(String),
          expect.any(Function),
          true,
          root
        );
        const targets = await waitFor(() => {
          const drawn = [
            ...document.querySelectorAll<HTMLElement>(`[elementtiming^="inbox-open:${root}:"]`),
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
        expect(read.sent[0]?.headers.has(DISPATCH_TIMING_HEADER)).toBe(false);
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
        [root, timing],
        [root, timing],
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

test("repeated presses and a return to a still-out read keep only the original request timed", async () => {
  restores.push(movableReadingPaneWidth(1440).restore);
  serve(cases[0].row);
  const { begin, lastPress } = timedVisit();
  const drawing = spyOn(timings, "drawInboxOpenResult");
  restores.push(() => drawing.mockRestore());
  const read = threadRead(cases[0]);
  const { unmount, queryClient } = renderInbox("/?item=reply:not-opened");
  try {
    await waitFor(() => expect(rowIds()).toContain(`reply:${root}`));
    press(shortRow(`reply:${root}`));
    const original = lastPress();
    press(shortRow(`reply:${root}`));
    expect(begin).toHaveBeenCalledTimes(1);
    press(shortRow("reply:also-not-opened"));
    press(shortRow(`reply:${root}`));
    const returned = lastPress();
    expect(returned).not.toBe(original);
    await read.answer();
    expect(read.sent).toHaveLength(1);
    expect(read.reads.getComment.mock.calls.filter(([id]) => id === root)).toEqual([
      [root, original],
    ]);
    expect(returned?.attempted).toBe(false);
    expect(returned?.requestStartedAt).toBeUndefined();
    expect(drawing).toHaveBeenCalledWith(
      returned,
      expect.any(String),
      expect.any(Function),
      false,
      root
    );
  } finally {
    unmount();
    queryClient.clear();
  }
});
