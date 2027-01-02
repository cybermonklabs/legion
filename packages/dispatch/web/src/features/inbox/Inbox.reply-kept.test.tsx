import { beforeAll, expect, spyOn, test } from "bun:test";
import type {
  Artifact,
  Ask,
  AskRead,
  Comment,
  GraphReferences,
  InboxRow,
  MyAnswersResponse,
  MyRepliesResponse,
  MyReplyRow,
} from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { act, cleanup, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { Link } from "react-router-dom";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { graphNode } from "../../__tests__/graph-fixture";
import { focusedName } from "../../__tests__/held-press";
import { noAnswer, refusal } from "../../__tests__/kept-page";
import { type WatchedScroll, watchScrolls } from "../../__tests__/scroll-box";
import {
  answerAskAnswers,
  answerInboxDismisses,
  answerIssueComments,
} from "../../__tests__/send-answers";
import { sentRequest, stopSend } from "../../__tests__/stop-late-write";
import { markPendingAskThreadInvalidation } from "../../api/ask-thread-freshness";
import { ApiError, api } from "../../api/client";
import {
  dismissedThreadsQuery,
  inboxQuery,
  inboxThreadsQuery,
  myAnswersQuery,
} from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { composerNameOf } from "../conversation/composer-names";
import { unsentDraftsOf } from "../conversation/unsent-drafts";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { replyRow } from "../threads/replies-fixture";
import { answerEntry, answersPage } from "./done-fixture";
import {
  installInboxApiMocks,
  issueAsk,
  mockAskReads,
  mockCommentThreadReads,
  postedComment,
} from "./inbox-fixture";
import {
  address,
  inboxIssue,
  mockIssueReads,
  onChangeAnswer,
  PHONE_LAYOUT_WIDTH,
  renderInbox,
  rowIds,
  selectedIds,
  selectionActions,
  setInboxViewport,
  shortRow,
  widenToReadingPane,
} from "./inbox-page-fixture";
import { buildInboxPath } from "./inbox-route";
import { layDismissedRows } from "./inbox-window-fixture";
import { clearReplyDraft } from "./reply-drafts";
import { threadSendKey } from "./ThreadBody";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const apiMocks = installInboxApiMocks();

const THREAD = "reply:comment-1";
const NEXT = "ask-b";
const LEFT_LINE = "This item left your Inbox.";
const LEFT_DONE = "This item left Done.";

function threadAboveAsk() {
  const next = inboxIssue(NEXT, "CORE-2", "Which format?");
  const root: Comment = {
    ...commentDeliveryFields(),
    anchor: null,
    ask_id: null,
    author: { id: "bob", kind: "user" },
    body: "The retry budget is too small.",
    created_at: "2026-10-12T00:00:00Z",
    edited_at: null,
    id: "comment-1",
    issue_key: "CORE-1",
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
  };
  const thread = replyRow("comment-1", {
    issue: { key: "CORE-1", title: "Fix the thing" },
    subject: "The retry budget",
    unread: false,
    unread_count: 0,
  });
  let threadRows: MyReplyRow[] = [thread];
  const sent = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockReturnValue(sent.promise);
  const listMyReplies = spyOn(api, "listMyReplies").mockImplementation(
    async (): Promise<MyRepliesResponse> => ({
      as_of: "2026-10-12T02:00:00Z",
      limit: 0,
      offset: 0,
      rows: [...threadRows],
      total: threadRows.length,
    })
  );
  const mocks = [
    spyOn(api, "getInbox").mockResolvedValue([next]),
    mockAskReads([next]),
    mockIssueReads(),
    listMyReplies,
    mockCommentThreadReads([{ comment: root, replies: [] }]),
    spyOn(api, "listAgents").mockResolvedValue([]),
    createComment,
  ];
  const settle = async (client: QueryClient) => {
    await waitFor(() => expect(client.isFetching()).toBe(0));
    await afterFrameAndTasks();
  };
  return {
    back: async (client: QueryClient) => {
      threadRows = [thread];
      await act(async () => {
        await client.invalidateQueries();
      });
      await settle(client);
    },
    createComment,
    listMyReplies,
    land: async (client: QueryClient, words: string) => {
      await act(async () => {
        sent.resolve({
          ...root,
          author: { id: "alice", kind: "user" },
          body: words,
          id: "comment-2",
          reply_to: "comment-1",
        });
        await sent.promise;
      });
      await settle(client);
    },
    leave: async (client: QueryClient) => {
      threadRows = [];
      await act(async () => {
        await client.invalidateQueries();
      });
      await settle(client);
    },
    refuse: async (client: QueryClient, leaving = false) => {
      if (leaving) threadRows = [];
      await act(async () => {
        sent.reject(new ApiError(400, { error: "Dispatch refused this reply." }));
        await sent.promise.catch(() => {});
        if (leaving) await client.invalidateQueries();
      });
      await settle(client);
    },
    open: async (user: UserEvent): Promise<HTMLElement> => {
      await waitFor(() => expect(rowIds()).toEqual([THREAD, NEXT]));
      await user.click(shortRow(THREAD));
      const shown = screen.queryByTestId("inbox-pane") ?? screen.getByTestId("inbox-reading-view");
      return within(shown).findByRole("textbox", { name: "Reply" });
    },
    restore: () => {
      for (const mock of mocks) mock.mockRestore();
    },
  };
}

test("beside the list, a thread that leaves the Inbox while the reader types a reply keeps the column, the box, the words and the focus; the next letters land in the box, and the page says the thread left", async () => {
  const user = userEvent.setup();
  const width = widenToReadingPane();
  const reads = threadAboveAsk();
  const { queryClient, unmount } = renderInbox();
  try {
    const box = await reads.open(user);
    await user.click(box);
    await user.keyboard("Raise it");
    const at = address();
    const pane = screen.getByTestId("inbox-pane");
    expect(within(pane).getByRole("button", { name: /^Dismiss/ })).toBeTruthy();
    expect(screen.queryByText(LEFT_LINE)).toBeNull();

    await reads.leave(queryClient);
    expect(rowIds()).toEqual([NEXT]);

    expect(screen.getByTestId("inbox-pane")).toBe(pane);
    expect(within(pane).getByRole("textbox", { name: "Reply" })).toBe(box);
    expect(box).toHaveFocus();
    expect(box).toHaveValue("Raise it");
    expect(screen.getByText(LEFT_LINE).getAttribute("role")).toBe("status");
    expect(within(pane).queryByRole("button", { name: /^Dismiss/ })).toBeNull();

    await user.keyboard(" to five");
    expect(box).toHaveValue("Raise it to five");
    expect(box).toHaveFocus();
    expect(address()).toBe(at);
    expect(screen.getByTestId("inbox-pane")).toBe(pane);
  } finally {
    unmount();
    width();
    reads.restore();
  }
});

test("beside the list, a thread that leaves the Inbox while its empty reply box holds the focus keeps the column on it, and the next letter lands in the box", async () => {
  const user = userEvent.setup();
  const width = widenToReadingPane();
  const reads = threadAboveAsk();
  const { queryClient, unmount } = renderInbox();
  try {
    const box = await reads.open(user);
    await user.click(box);
    expect(box).toHaveValue("");
    const at = address();

    await reads.leave(queryClient);
    expect(rowIds()).toEqual([NEXT]);
    expect(within(screen.getByTestId("inbox-pane")).getByRole("textbox", { name: "Reply" })).toBe(
      box
    );
    expect(box).toHaveFocus();

    await user.keyboard("o");
    expect(box).toHaveValue("o");
    expect(address()).toBe(at);
  } finally {
    unmount();
    width();
    reads.restore();
  }
});

test("beside the list, a thread that leaves the Inbox while its box holds words and the focus is out of it keeps the column and the words, and j then selects the row that took its place", async () => {
  const user = userEvent.setup();
  const width = widenToReadingPane();
  const reads = threadAboveAsk();
  const { queryClient, unmount } = renderInbox();
  try {
    const box = await reads.open(user);
    await user.click(box);
    await user.keyboard("Raise it");
    act(() => box.blur());
    expect(document.activeElement).toBe(document.body);

    await reads.leave(queryClient);
    expect(rowIds()).toEqual([NEXT]);
    const pane = screen.getByTestId("inbox-pane");
    expect(within(pane).getByRole("textbox", { name: "Reply" })).toBe(box);
    expect(box).toHaveValue("Raise it");
    expect(screen.getByText(LEFT_LINE).getAttribute("role")).toBe("status");

    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual([NEXT]));
    expect(within(screen.getByTestId("inbox-pane")).getByTestId(`ask-${NEXT}`)).toBeTruthy();
    expect(screen.queryByText(LEFT_LINE)).toBeNull();
  } finally {
    unmount();
    width();
    reads.restore();
  }
});

test("beside the list, an answered ask's thread that leaves the Inbox while its reply box holds words keeps the column, the box and the words", async () => {
  const user = userEvent.setup();
  const width = widenToReadingPane();
  const open = inboxIssue(NEXT, "CORE-2", "Which format?");
  const settled = issueAsk({
    answer: { at: "2026-09-11T03:00:00Z", selected: [], text: "Ship it.", user: "bob" },
    id: "ask-done",
    issue: { assignee: "bob", key: "CORE-3", title: "Bob's issue" },
    issue_key: "CORE-3",
    question: "Which approach?",
    state: "answered",
  });
  let threadRows: MyReplyRow[] = [
    replyRow("ask-done", {
      issue: { key: "CORE-3", title: "Bob's issue" },
      kind: "ask",
      ref: "/issues/CORE-3/asks/ask-done",
      subject: "Which approach?",
      unread: false,
      unread_count: 0,
    }),
  ];
  const mocks = [
    spyOn(api, "getInbox").mockResolvedValue([open]),
    mockAskReads([open, settled]),
    mockIssueReads(),
    spyOn(api, "listMyReplies").mockImplementation(
      async (): Promise<MyRepliesResponse> => ({
        as_of: "2026-10-12T02:00:00Z",
        limit: 0,
        offset: 0,
        rows: [...threadRows],
        total: threadRows.length,
      })
    ),
  ];
  const { queryClient, unmount } = renderInbox();
  try {
    await waitFor(() => expect(rowIds()).toContain("reply:ask-done"));
    await user.click(shortRow("reply:ask-done"));
    const pane = screen.getByTestId("inbox-pane");
    const box = await within(pane).findByRole("textbox", { name: "Reply" });
    await user.click(box);
    await user.keyboard("Thanks, shipping it");
    act(() => box.blur());

    threadRows = [];
    await act(async () => {
      await queryClient.invalidateQueries();
    });
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    await afterFrameAndTasks();
    expect(rowIds()).toEqual([NEXT]);
    expect(screen.getByTestId("inbox-pane")).toBe(pane);
    expect(within(pane).getByRole("textbox", { name: "Reply" })).toBe(box);
    expect(box).toHaveValue("Thanks, shipping it");
    expect(screen.getByText(LEFT_LINE).getAttribute("role")).toBe("status");
  } finally {
    unmount();
    width();
    for (const mock of mocks) mock.mockRestore();
  }
});

test("beside the list, a thread that leaves the Inbox with nothing typed in its box and the focus out of it leaves the column with its row, and the next row is selected", async () => {
  const width = widenToReadingPane();
  const reads = threadAboveAsk();
  const { queryClient, unmount } = renderInbox(buildInboxPath({ item: THREAD }));
  try {
    await waitFor(() => expect(selectedIds()).toEqual([THREAD]));
    const box = await within(screen.getByTestId("inbox-pane")).findByRole("textbox", {
      name: "Reply",
    });
    expect(document.activeElement).toBe(document.body);
    expect(box).toHaveValue("");

    await reads.leave(queryClient);
    expect(rowIds()).toEqual([NEXT]);
    await waitFor(() => expect(selectedIds()).toEqual([NEXT]));
    const pane = screen.getByTestId("inbox-pane");
    expect(within(pane).getByTestId(`ask-${NEXT}`)).toBeTruthy();
    expect(within(pane).queryByRole("textbox", { name: "Reply" })).toBeNull();
    expect(screen.queryByText(LEFT_LINE)).toBeNull();
  } finally {
    unmount();
    width();
    reads.restore();
  }
});

test("a thread kept beside the list for the reply typed in its box lets the column move on to the next row once that reply is sent", async () => {
  const user = userEvent.setup();
  const width = widenToReadingPane();
  const reads = threadAboveAsk();
  const { queryClient, unmount } = renderInbox();
  try {
    const box = await reads.open(user);
    await user.click(box);
    await user.keyboard("Raise it");
    await reads.leave(queryClient);
    const pane = within(screen.getByTestId("inbox-pane"));
    expect(pane.getByRole("textbox", { name: "Reply" })).toBe(box);

    await user.click(pane.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(reads.createComment).toHaveBeenCalledTimes(1));
    await reads.land(queryClient, "Raise it");

    await waitFor(() => expect(selectedIds()).toEqual([NEXT]));
    expect(rowIds()).toEqual([NEXT]);
    const next = screen.getByTestId("inbox-pane");
    expect(within(next).getByTestId(`ask-${NEXT}`)).toBeTruthy();
    expect(within(next).queryByRole("textbox", { name: "Reply" })).toBeNull();
  } finally {
    unmount();
    width();
    reads.restore();
  }
});

test("a thread kept beside the list for the reply typed in its box lets the column move on once the reader picks another row, and the words wait at the thread for its return", async () => {
  const user = userEvent.setup();
  const width = widenToReadingPane();
  const reads = threadAboveAsk();
  const { queryClient, unmount } = renderInbox();
  try {
    const box = await reads.open(user);
    await user.click(box);
    await user.keyboard("Raise it");
    await reads.leave(queryClient);
    expect(within(screen.getByTestId("inbox-pane")).getByRole("textbox", { name: "Reply" })).toBe(
      box
    );

    await user.click(shortRow(NEXT));
    await waitFor(() => expect(selectedIds()).toEqual([NEXT]));
    expect(within(screen.getByTestId("inbox-pane")).getByTestId(`ask-${NEXT}`)).toBeTruthy();
    expect(screen.queryByText(LEFT_LINE)).toBeNull();

    await reads.back(queryClient);
    expect(rowIds()).toEqual([THREAD, NEXT]);
    await user.click(shortRow(THREAD));
    const again = await within(screen.getByTestId("inbox-pane")).findByRole("textbox", {
      name: "Reply",
    });
    expect(again).toHaveValue("Raise it");
  } finally {
    unmount();
    width();
    reads.restore();
  }
});

test.each([
  ["a tablet", PHONE_LAYOUT_WIDTH],
  ["a phone", 390],
])(
  "below the column's width, on %s, a reading view whose thread leaves the Inbox while the reader types keeps the view, the box, the words and the focus, the next letters land in the box, and Back leaves it for the list",
  async (_device, width) => {
    const user = userEvent.setup();
    const restoreWidth = setInboxViewport({ width });
    const reads = threadAboveAsk();
    const { queryClient, unmount } = renderInbox("/?group=none");
    try {
      const box = await reads.open(user);
      const view = screen.getByTestId("inbox-reading-view");
      await user.click(box);
      await user.keyboard("Raise it");
      const at = address();

      await reads.leave(queryClient);
      expect(screen.getByTestId("inbox-reading-view")).toBe(view);
      expect(within(view).getByRole("textbox", { name: "Reply" })).toBe(box);
      expect(box).toHaveFocus();
      expect(box).toHaveValue("Raise it");
      expect(screen.getByText(LEFT_LINE).getAttribute("role")).toBe("status");

      await user.keyboard(" now");
      expect(box).toHaveValue("Raise it now");
      expect(address()).toBe(at);

      await user.click(within(view).getByRole("button", { name: "Back to the Inbox list" }));
      await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).toBeNull());
      expect(rowIds()).toEqual([NEXT]);
      expect(screen.queryByText(LEFT_LINE)).toBeNull();
    } finally {
      unmount();
      restoreWidth();
      reads.restore();
    }
  }
);

test("beside the list, the reader's own Dismiss from the column's head takes a thread whose box holds words out of the column, the next row is selected, and the words wait at the thread", async () => {
  const user = userEvent.setup();
  const width = widenToReadingPane();
  const reads = threadAboveAsk();
  const settle = Promise.withResolvers<{ dismissed: number }>();
  const dismisses = answerInboxDismisses().mockReturnValue(settle.promise);
  const { queryClient, unmount } = renderInbox();
  try {
    const box = await reads.open(user);
    await user.click(box);
    await user.keyboard("Raise it");
    const pane = screen.getByTestId("inbox-pane");
    await user.click(within(pane).getByRole("button", { name: /^Dismiss/ }));
    await waitFor(() => expect(dismisses).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(rowIds()).toEqual([NEXT]));
    await waitFor(() => expect(selectedIds()).toEqual([NEXT]));
    const next = screen.getByTestId("inbox-pane");
    expect(within(next).getByTestId(`ask-${NEXT}`)).toBeTruthy();
    expect(within(next).queryByRole("textbox", { name: "Reply" })).toBeNull();
    expect(screen.queryByText(LEFT_LINE)).toBeNull();
    expect(unsentDraftsOf(queryClient).read(composerNameOf(threadSendKey("comment-1")))?.body).toBe(
      "Raise it"
    );
  } finally {
    await act(async () => {
      settle.resolve({ dismissed: 1 });
    });
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    unmount();
    width();
    dismisses.mockRestore();
    reads.restore();
  }
});

test("below the column's width, the bar's Dismiss of the open thread whose box holds words hands the reading view on to the next row", async () => {
  const user = userEvent.setup();
  const restoreWidth = setInboxViewport({ width: PHONE_LAYOUT_WIDTH });
  const reads = threadAboveAsk();
  const settle = Promise.withResolvers<{ dismissed: number }>();
  const dismisses = answerInboxDismisses().mockReturnValue(settle.promise);
  const { queryClient, unmount } = renderInbox("/?group=none");
  try {
    const box = await reads.open(user);
    await user.click(box);
    await user.keyboard("Raise it");
    const view = screen.getByTestId("inbox-reading-view");
    await user.click(within(view).getByTestId("inbox-pane-scroller"));
    await user.keyboard("x");
    await screen.findByText("1 selected");
    await user.click(
      (await selectionActions(user, "Dismiss selected threads")).getByRole("button", {
        name: "Dismiss selected threads",
      })
    );
    await waitFor(() => expect(dismisses).toHaveBeenCalledTimes(1));
    await waitFor(() =>
      expect(screen.getByTestId("inbox-reading-view").dataset.inboxReadingRow).toBe(NEXT)
    );
    expect(screen.queryByRole("textbox", { name: "Reply" })).toBeNull();
    expect(screen.queryByText(LEFT_LINE)).toBeNull();
  } finally {
    await act(async () => {
      settle.resolve({ dismissed: 1 });
    });
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    unmount();
    restoreWidth();
    dismisses.mockRestore();
    reads.restore();
  }
});

test("beside the list, a thread the reader's search hides while its box holds words stays in the column with its Dismiss, and the page says nothing left", async () => {
  const user = userEvent.setup();
  const width = widenToReadingPane();
  const reads = threadAboveAsk();
  const { unmount } = renderInbox();
  try {
    const box = await reads.open(user);
    await user.click(box);
    await user.keyboard("Raise it");
    act(() => box.blur());
    const pane = screen.getByTestId("inbox-pane");

    await user.click(screen.getByRole("searchbox", { name: "Search asks" }));
    await user.keyboard("format");
    await waitFor(() => expect(rowIds()).toEqual([NEXT]));
    await afterFrameAndTasks();
    expect(screen.getByTestId("inbox-pane")).toBe(pane);
    expect(within(pane).getByRole("textbox", { name: "Reply" })).toHaveValue("Raise it");
    expect(within(pane).getByRole("button", { name: /^Dismiss/ })).toBeTruthy();
    expect(screen.queryByText(LEFT_LINE)).toBeNull();
  } finally {
    unmount();
    width();
    reads.restore();
  }
});

test("beside the list, a thread whose reply Dispatch refused keeps its column, the refused words and the refusal when it leaves the Inbox with the focus out of its box", async () => {
  const user = userEvent.setup();
  const width = widenToReadingPane();
  const reads = threadAboveAsk();
  reads.createComment.mockRejectedValue(new ApiError(400, { error: "Dispatch refused this." }));
  const { queryClient, unmount } = renderInbox();
  try {
    const box = await reads.open(user);
    await user.click(box);
    await user.keyboard("Raise it");
    const pane = screen.getByTestId("inbox-pane");
    await user.click(within(pane).getByRole("button", { name: "Send" }));
    await waitFor(() => expect(reads.createComment).toHaveBeenCalledTimes(1));
    await within(pane).findByRole("alert");
    act(() => (document.activeElement as HTMLElement | null)?.blur());
    expect(document.activeElement).toBe(document.body);
    expect(unsentDraftsOf(queryClient).read(composerNameOf(threadSendKey("comment-1")))).toBe(
      undefined
    );

    await reads.leave(queryClient);
    expect(rowIds()).toEqual([NEXT]);
    expect(screen.getByTestId("inbox-pane")).toBe(pane);
    expect(within(pane).getByRole("textbox", { name: "Reply" })).toHaveValue("Raise it");
    expect(within(pane).getByRole("alert")).toBeTruthy();
    expect(screen.getByText(LEFT_LINE).getAttribute("role")).toBe("status");
  } finally {
    unmount();
    width();
    reads.restore();
  }
});

test("beside the list, an open ask's thread whose answer box holds words keeps the column, the box and the words when it leaves the Inbox with the focus out of the box", async () => {
  const user = userEvent.setup();
  const width = widenToReadingPane();
  const next = inboxIssue(NEXT, "CORE-2", "Which format?");
  const open = inboxIssue("ask-open", "CORE-3", "Which approach?");
  let threadRows: MyReplyRow[] = [
    replyRow("ask-open", {
      issue: { key: "CORE-3", title: "CORE-3 title" },
      kind: "ask",
      ref: "/issues/CORE-3/asks/ask-open",
      subject: "Which approach?",
      unread: false,
      unread_count: 0,
    }),
  ];
  const mocks = [
    spyOn(api, "getInbox").mockResolvedValue([next]),
    mockAskReads([next, open]),
    mockIssueReads(),
    spyOn(api, "listMyReplies").mockImplementation(
      async (): Promise<MyRepliesResponse> => ({
        as_of: "2026-10-12T02:00:00Z",
        limit: 0,
        offset: 0,
        rows: [...threadRows],
        total: threadRows.length,
      })
    ),
  ];
  const { queryClient, unmount } = renderInbox();
  try {
    await waitFor(() => expect(rowIds()).toContain("reply:ask-open"));
    await user.click(shortRow("reply:ask-open"));
    const pane = screen.getByTestId("inbox-pane");
    const answer = await within(pane).findByLabelText("Your answer");
    await user.click(answer);
    await user.keyboard("The second one");
    act(() => answer.blur());

    threadRows = [];
    await act(async () => {
      await queryClient.invalidateQueries();
    });
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    await afterFrameAndTasks();
    expect(rowIds()).toEqual([NEXT]);
    expect(screen.getByTestId("inbox-pane")).toBe(pane);
    expect(within(pane).getByLabelText("Your answer")).toHaveValue("The second one");
    expect(screen.getByText(LEFT_LINE).getAttribute("role")).toBe("status");
  } finally {
    unmount();
    width();
    for (const mock of mocks) mock.mockRestore();
  }
});

function doneThreads() {
  const thread = (id: string, dismissed: boolean): MyReplyRow =>
    replyRow(id, {
      ...(dismissed ? { dismissed_at: "2026-10-12T01:00:00Z" } : {}),
      issue: { key: "CORE-1", title: "Fix the thing" },
      subject: id === "comment-1" ? "The retry budget" : "Other",
      unread: false,
      unread_count: 0,
    });
  const state = {
    dismissed: [thread("comment-1", true), thread("comment-9", true)],
    inbox: [] as MyReplyRow[],
  };
  const page = (rows: readonly MyReplyRow[]): MyRepliesResponse => ({
    as_of: "2026-10-12T02:00:00Z",
    limit: 0,
    offset: 0,
    rows: [...rows],
    total: rows.length,
  });
  const root = (id: string): Comment => ({
    ...commentDeliveryFields(),
    anchor: null,
    ask_id: null,
    author: { id: "bob", kind: "user" },
    body: "The retry budget is too small.",
    created_at: "2026-10-12T00:00:00Z",
    edited_at: null,
    id,
    issue_key: "CORE-1",
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
  });
  const laid = layDismissedRows("inbox-list", false);
  const mocks = [
    spyOn(api, "getInbox").mockResolvedValue([]),
    mockIssueReads(),
    spyOn(api, "listMyReplies").mockImplementation(async (asked) =>
      page(asked.state === "dismissed" ? state.dismissed : state.inbox)
    ),
    mockCommentThreadReads([
      { comment: root("comment-1"), replies: [] },
      { comment: root("comment-9"), replies: [] },
    ]),
    spyOn(api, "listAgents").mockResolvedValue([]),
    spyOn(api, "listMyAnswers").mockResolvedValue(answersPage([])),
    spyOn(api, "listMyAgreements").mockResolvedValue({ limit: 200, offset: 0, rows: [], total: 0 }),
  ];
  return {
    back: async (client: QueryClient) => {
      state.dismissed = [thread("comment-9", true)];
      state.inbox = [thread("comment-1", false)];
      await act(async () => {
        await client.invalidateQueries();
      });
      await waitFor(() => expect(client.isFetching()).toBe(0));
      await afterFrameAndTasks();
    },
    restore: () => {
      laid();
      for (const mock of mocks) mock.mockRestore();
    },
  };
}

const STRIP_VIEW = "[data-inbox-reading-row]";

test.each([1440, 1024, PHONE_LAYOUT_WIDTH])(
  "in Done at %i px, a dismissed thread whose box holds words keeps its box when a reply of someone else's takes it back into the Inbox, and the page says it left Done",
  async (px) => {
    const user = userEvent.setup();
    const restoreWidth = setInboxViewport({ width: px });
    const reads = doneThreads();
    const { queryClient, unmount } = renderInbox("/?show=done&group=none");
    try {
      await waitFor(() =>
        expect([...rowIds()].sort()).toEqual(["reply:comment-1", "reply:comment-9"])
      );
      await user.click(shortRow(THREAD));
      const strip = document.querySelector<HTMLElement>(STRIP_VIEW);
      const shown = strip ?? screen.getByTestId("inbox-pane");
      const box = await within(shown).findByRole("textbox", { name: "Reply" });
      await user.click(box);
      await user.keyboard("Raise it");
      if (strip !== null) {
        await user.click(within(strip).getByRole("button", { name: "More" }));
      }
      expect(within(shown).getByRole("button", { name: /^Move to Inbox/ })).toBeTruthy();
      if (strip !== null) {
        await user.click(within(strip).getByRole("button", { name: "More" }));
        await user.click(box);
      }

      await reads.back(queryClient);
      expect(rowIds()).toEqual(["reply:comment-9"]);
      expect(within(shown).getByRole("textbox", { name: "Reply" })).toBe(box);
      expect(box).toHaveFocus();
      expect(box).toHaveValue("Raise it");
      if (strip !== null) {
        await user.click(within(strip).getByRole("button", { name: "More" }));
      }
      expect(within(shown).queryByRole("button", { name: /^Move to Inbox/ })).toBeNull();
      expect(screen.getByText(LEFT_DONE).getAttribute("role")).toBe("status");
      expect(screen.queryByText(LEFT_LINE)).toBeNull();
    } finally {
      unmount();
      restoreWidth();
      reads.restore();
    }
  }
);

for (const leave of ["Back", "Escape"] as const) {
  test(`below the split width, ${leave} from a thread kept for the reply typed in it puts the focus on the row at its place`, async () => {
    const user = userEvent.setup();
    const restoreWidth = setInboxViewport({ width: PHONE_LAYOUT_WIDTH });
    const restoreFocus = emulateChromiumFocusFixup();
    const reads = threadAboveAsk();
    const { queryClient, unmount } = renderInbox("/?group=none");
    try {
      await waitFor(() => expect(rowIds()).toEqual([THREAD, NEXT]));
      await user.click(shortRow(THREAD));
      const view = await screen.findByTestId("inbox-reading-view");
      await user.click(await within(view).findByRole("textbox", { name: "Reply" }));
      await user.keyboard("Raise it");

      await reads.leave(queryClient);
      expect(screen.getByTestId("inbox-reading-view")).toBe(view);
      await leaveReadingView(user, view, leave);
      expect(shortRow(NEXT)).toHaveFocus();
    } finally {
      unmount();
      restoreFocus();
      restoreWidth();
      reads.restore();
    }
  });

  test.each(["another row", "no row"] as const)(
    `below the split width, ${leave} from a question that somebody else answered while the reader typed in it, with %s left, puts the focus at its place`,
    async (left) => {
      const user = userEvent.setup();
      const restoreWidth = setInboxViewport({ width: PHONE_LAYOUT_WIDTH });
      const restoreFocus = emulateChromiumFocusFixup();
      const first = inboxIssue("ask-a", "CORE-1", "Which approach?");
      const second = inboxIssue(NEXT, "CORE-2", "Which format?");
      const rows = left === "no row" ? [first] : [second, first];
      let served = rows;
      const mocks = [
        spyOn(api, "getInbox").mockImplementation(async () => served),
        mockAskReads([first, second]),
        mockIssueReads(),
      ];
      const { queryClient, unmount } = renderInbox("/?group=none");
      try {
        await waitFor(() => expect(rowIds()).toContain("ask-a"));
        await user.click(shortRow("ask-a"));
        const view = await screen.findByTestId("inbox-reading-view");
        await user.click(await within(view).findByLabelText("Your answer"));
        await user.keyboard("The second one");

        served = rows.filter(({ id }) => id !== "ask-a");
        await act(async () => {
          await queryClient.refetchQueries({ queryKey: ["inbox"] });
        });
        await afterFrameAndTasks();
        expect(screen.getByTestId("inbox-reading-view")).toBe(view);
        await leaveReadingView(user, view, leave);
        if (left === "another row") expect(shortRow(NEXT)).toHaveFocus();
        else expect(screen.getByTestId("inbox-list")).toHaveFocus();
      } finally {
        unmount();
        restoreFocus();
        restoreWidth();
        for (const mock of mocks) mock.mockRestore();
      }
    }
  );
}

async function leaveReadingView(user: UserEvent, view: HTMLElement, leave: "Back" | "Escape") {
  if (leave === "Back") {
    await user.click(within(view).getByRole("button", { name: "Back to the Inbox list" }));
  } else {
    act(() => within(view).getByTestId("inbox-pane-scroller").focus());
    await user.keyboard("{Escape}");
  }
  await waitFor(() => expect(view.isConnected).toBe(false));
  await afterFrameAndTasks();
}

test("in Done below the split width, a dismissed thread opened with nothing typed closes its reading view when it goes back into the Inbox, and the page says it left Done", async () => {
  const restoreWidth = setInboxViewport({ width: PHONE_LAYOUT_WIDTH });
  const reads = doneThreads();
  const { queryClient, unmount } = renderInbox(
    `/?show=done&group=none&item=${encodeURIComponent(THREAD)}`
  );
  try {
    await within(await screen.findByTestId("inbox-reading-view")).findByRole("textbox", {
      name: "Reply",
    });
    expect(document.activeElement).toBe(document.body);

    await reads.back(queryClient);
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).toBeNull());
    expect(rowIds()).toEqual(["reply:comment-9"]);
    expect(screen.getByText(LEFT_DONE).getAttribute("role")).toBe("status");
    expect(screen.queryByText(LEFT_LINE)).toBeNull();
  } finally {
    unmount();
    restoreWidth();
    reads.restore();
  }
});

test("in the drawer, a thread card the reader is typing in stays after its thread left the Inbox, draws no Mark read and no Dismiss, and the page says it left", async () => {
  const user = userEvent.setup();
  const reads = threadAboveAsk();
  const { queryClient, unmount } = renderInbox("/?group=none", { pane: false });
  try {
    await waitFor(() => expect(rowIds()).toEqual([THREAD, NEXT]));
    const card = shortRow(THREAD);
    const box = await within(card).findByRole("textbox", { name: "Reply" });
    await user.click(box);
    await user.keyboard("Raise it");
    expect(within(card).getByRole("button", { name: "Mark read" })).toBeTruthy();
    expect(within(card).getByRole("button", { name: /^Dismiss/ })).toBeTruthy();
    expect(screen.queryByText(LEFT_LINE)).toBeNull();

    await reads.leave(queryClient);
    expect(rowIds()).toEqual([THREAD, NEXT]);
    expect(shortRow(THREAD)).toBe(card);
    expect(box).toHaveFocus();
    expect(box).toHaveValue("Raise it");
    expect(within(card).queryByRole("button", { name: "Mark read" })).toBeNull();
    expect(within(card).queryByRole("button", { name: /^Dismiss/ })).toBeNull();
    expect(screen.getByText(LEFT_LINE).getAttribute("role")).toBe("status");

    await user.keyboard(" now");
    expect(box).toHaveValue("Raise it now");
    await user.click(within(card).getByRole("button", { name: "More" }));
    expect(within(card).getByRole("menuitem", { name: "Open page" })).toBeTruthy();
  } finally {
    unmount();
    reads.restore();
  }
});

test("in the drawer, an open question's card the reader is answering stays after it left the Inbox, draws no Snooze, and the page says it left", async () => {
  const user = userEvent.setup();
  const first = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const second = inboxIssue(NEXT, "CORE-2", "Which format?");
  let served = [first, second];
  const mocks = [
    spyOn(api, "getInbox").mockImplementation(async () => served),
    mockAskReads([first, second]),
    mockIssueReads(),
  ];
  const { queryClient, unmount } = renderInbox("/?group=none", { pane: false });
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", NEXT]));
    const card = shortRow("ask-a");
    const answer = await within(card).findByLabelText("Your answer");
    await user.click(answer);
    await user.keyboard("The second one");
    expect(card.querySelector("[data-inbox-snooze]")).not.toBeNull();
    expect(screen.queryByText(LEFT_LINE)).toBeNull();

    served = [second];
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    await afterFrameAndTasks();
    expect(shortRow("ask-a")).toBe(card);
    expect(answer).toHaveFocus();
    expect(answer).toHaveValue("The second one");
    expect(card.querySelector("[data-inbox-snooze]")).toBeNull();
    expect(screen.getByText(LEFT_LINE).getAttribute("role")).toBe("status");
  } finally {
    unmount();
    for (const mock of mocks) mock.mockRestore();
  }
});

test("in the drawer, a question card whose own Answer is out when a read drops it draws its Snooze, and the page says nothing left", async () => {
  const user = userEvent.setup();
  const first = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const second = inboxIssue(NEXT, "CORE-2", "Which format?");
  let served = [first, second];
  const response = Promise.withResolvers<Ask>();
  const mocks = [
    spyOn(api, "getInbox").mockImplementation(async () => served),
    mockAskReads([first, second]),
    mockIssueReads(),
    answerAskAnswers().mockReturnValue(response.promise),
  ];
  const { queryClient, unmount } = renderInbox("/?group=none", { pane: false });
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", NEXT]));
    const card = shortRow("ask-a");
    const answer = await within(card).findByLabelText("Your answer");
    await user.click(answer);
    await user.keyboard("The second one");
    await user.click(within(card).getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(mocks[3]).toHaveBeenCalledTimes(1));

    served = [second];
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    await afterFrameAndTasks();
    expect(shortRow("ask-a")).toBe(card);
    expect(card.querySelector("[data-inbox-snooze]")).not.toBeNull();
    expect(screen.queryByText(LEFT_LINE)).toBeNull();
  } finally {
    await act(async () => {
      response.resolve({
        ...first,
        answer: { at: "2026-09-11T03:00:00Z", selected: [], text: "The second one", user: "alice" },
        state: "answered",
      });
      await response.promise;
    });
    unmount();
    for (const mock of mocks) mock.mockRestore();
  }
});

function openQuestions(first: Partial<InboxRow> = {}) {
  const shown = inboxIssue("ask-a", "CORE-1", "Which approach?", first);
  const second = inboxIssue(NEXT, "CORE-2", "Which format?");
  let served = [shown, second];
  const mocks = [
    spyOn(api, "getInbox").mockImplementation(async () => served),
    mockAskReads([shown, second]),
    mockIssueReads(),
  ];
  return {
    first: shown,
    leave: async (client: QueryClient) => {
      served = [second];
      await act(async () => {
        await client.refetchQueries({ queryKey: ["inbox"] });
      });
      await afterFrameAndTasks();
    },
    restore: () => {
      for (const mock of mocks) mock.mockRestore();
    },
  };
}

test.each([1440, 1024, PHONE_LAYOUT_WIDTH])(
  "at %i px, an open question kept for the answer typed into it after it left the Inbox draws no Snooze, and the page says it left",
  async (px) => {
    const user = userEvent.setup();
    const restoreWidth = setInboxViewport({ width: px });
    const reads = openQuestions();
    const { queryClient, unmount } = renderInbox("/?group=none&item=ask-a");
    try {
      const shown = await waitFor(
        () => document.querySelector<HTMLElement>(STRIP_VIEW) ?? screen.getByTestId("inbox-pane")
      );
      const answer = await within(shown).findByLabelText("Your answer");
      await user.click(answer);
      await user.keyboard("The second one");
      expect(shown.querySelector("[data-inbox-snooze]")).not.toBeNull();
      expect(screen.queryByText(LEFT_LINE)).toBeNull();

      await reads.leave(queryClient);
      expect(rowIds()).toEqual([NEXT]);
      expect(within(shown).getByTestId("ask-ask-a")).toBeTruthy();
      expect(within(shown).getByLabelText("Your answer")).toHaveValue("The second one");
      expect(shown.querySelector("[data-inbox-snooze]")).toBeNull();
      expect(screen.getByText(LEFT_LINE).getAttribute("role")).toBe("status");
    } finally {
      unmount();
      restoreWidth();
      reads.restore();
    }
  }
);

test("beside the list, a question whose own Answer is out when a read drops it keeps its Snooze, and the page says nothing left", async () => {
  const user = userEvent.setup();
  const width = widenToReadingPane();
  const reads = openQuestions();
  const response = Promise.withResolvers<Ask>();
  const answerAsk = answerAskAnswers().mockReturnValue(response.promise);
  const { queryClient, unmount } = renderInbox("/?group=none&item=ask-a");
  try {
    const pane = await screen.findByTestId("inbox-pane");
    const answer = await within(pane).findByLabelText("Your answer");
    await user.click(answer);
    await user.keyboard("The second one");
    await user.click(within(pane).getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));

    await reads.leave(queryClient);
    expect(rowIds()).toEqual([NEXT]);
    expect(within(pane).getByTestId("ask-ask-a")).toBeTruthy();
    expect(pane.querySelector("[data-inbox-snooze]")).not.toBeNull();
    expect(screen.queryByText(LEFT_LINE)).toBeNull();
  } finally {
    await act(async () => {
      response.resolve({
        ...reads.first,
        answer: { at: "2026-09-11T03:00:00Z", selected: [], text: "The second one", user: "alice" },
        state: "answered",
      });
      await response.promise;
    });
    unmount();
    width();
    answerAsk.mockRestore();
    reads.restore();
  }
});

test.each(["listed", "kept"] as const)(
  "beside the list, a Referenced by Retry pressed from the keyboard in a question %s in the column hands the focus to Referenced by once its read lands",
  async (where) => {
    const user = userEvent.setup();
    const width = widenToReadingPane();
    const reads = openQuestions({ referenced_by_count: 1 });
    apiMocks.getReferences.mockRejectedValue(new Error("offline"));
    const references = Promise.withResolvers<GraphReferences>();
    const { queryClient, unmount } = renderInbox("/?group=none&item=ask-a", { main: true });
    try {
      const pane = await screen.findByTestId("inbox-pane");
      const answer = await within(pane).findByLabelText("Your answer");
      await user.click(answer);
      await user.keyboard("The second one");
      act(() => answer.blur());
      if (where === "kept") {
        await reads.leave(queryClient);
        expect(screen.getByText(LEFT_LINE).getAttribute("role")).toBe("status");
      }
      expect(rowIds()).toEqual(where === "kept" ? [NEXT] : ["ask-a", NEXT]);
      const toggle = within(pane).getByRole("button", { name: "Referenced by (1)" });
      await user.click(toggle);
      const retry = await within(pane).findByRole("button", { name: "Retry" });
      apiMocks.getReferences.mockReturnValue(references.promise);
      act(() => retry.focus());

      await user.keyboard("{Enter}");
      await waitFor(() => expect(retry).toHaveAttribute("aria-disabled", "true"));
      expect(retry).toHaveFocus();
      await act(async () => {
        references.resolve({ edges: [], node: graphNode({ id: "ask-a", kind: "ask" }) });
        await references.promise;
      });
      await waitFor(() => expect(retry.isConnected).toBe(false));
      await afterFrameAndTasks();
      expect({
        onBody: document.activeElement === document.body,
        onToggle: document.activeElement === toggle,
        shown:
          screen.getByTestId("inbox-pane") === pane &&
          within(pane).queryByTestId("ask-ask-a") !== null,
      }).toEqual({ onBody: false, onToggle: true, shown: true });
    } finally {
      unmount();
      width();
      reads.restore();
    }
  }
);

function ownAnsweredAskThread() {
  const open = inboxIssue(NEXT, "CORE-2", "Which format?");
  const settled = issueAsk({
    answer: { at: "2026-09-11T03:00:00Z", selected: [], text: "Ship it.", user: "alice" },
    id: "ask-done",
    issue: { assignee: "alice", key: "CORE-3", title: "CORE-3 title" },
    issue_key: "CORE-3",
    question: "Which approach?",
    state: "answered",
  });
  let threadRows: MyReplyRow[] = [
    replyRow("ask-done", {
      issue: { key: "CORE-3", title: "CORE-3 title" },
      kind: "ask",
      ref: "/issues/CORE-3/asks/ask-done",
      subject: "Which approach?",
      unread: false,
      unread_count: 0,
    }),
  ];
  const sent = Promise.withResolvers<Comment>();
  const reply = answerIssueComments().mockReturnValue(sent.promise);
  const asks: InboxRow[] = [open, settled];
  const mocks = [
    spyOn(api, "getInbox").mockResolvedValue([open]),
    mockAskReads(asks),
    mockIssueReads(),
    spyOn(api, "listMyReplies").mockImplementation(
      async (): Promise<MyRepliesResponse> => ({
        as_of: "2026-10-12T02:00:00Z",
        limit: 0,
        offset: 0,
        rows: [...threadRows],
        total: threadRows.length,
      })
    ),
    reply,
  ];
  return {
    leave: async (client: QueryClient) => {
      threadRows = [];
      await act(async () => {
        await client.invalidateQueries();
      });
      await waitFor(() => expect(client.isFetching()).toBe(0));
      await afterFrameAndTasks();
    },
    reopen: async (client: QueryClient) => {
      asks[1] = { ...settled, state: "open" };
      await act(async () => {
        await client.invalidateQueries();
      });
      await waitFor(() => expect(client.isFetching()).toBe(0));
      await afterFrameAndTasks();
    },
    change: async (user: UserEvent) => {
      const pane = await screen.findByTestId("inbox-pane");
      await user.click(await within(pane).findByRole("button", { name: "Change answer" }));
      const box = await within(pane).findByLabelText("Your answer");
      expect(box).toHaveValue("Ship it.");
      await user.click(box);
      await user.keyboard("{End} Hold the rest.");
      act(() => box.blur());
      expect(document.activeElement).toBe(document.body);
      return { box, pane };
    },
    sendReply: async (user: UserEvent) => {
      const pane = await screen.findByTestId("inbox-pane");
      const box = await within(pane).findByRole("textbox", { name: "Reply" });
      await user.click(box);
      await user.keyboard("Raise it");
      await user.click(within(pane).getByRole("button", { name: "Reply" }));
      await waitFor(() => expect(reply).toHaveBeenCalledTimes(1));
      return pane;
    },
    refuse: async (client: QueryClient, leaving = false) => {
      if (leaving) threadRows = [];
      await act(async () => {
        sent.reject(new ApiError(400, { error: "Dispatch refused this reply." }));
        await sent.promise.catch(() => {});
        if (leaving) await client.invalidateQueries();
      });
      await waitFor(() => expect(client.isFetching()).toBe(0));
      await afterFrameAndTasks();
    },
    restore: () => {
      for (const mock of mocks) mock.mockRestore();
    },
  };
}

test("beside the list, an answered question's thread whose recorded answer the reader is changing keeps the column and the changed words when it leaves the Inbox with the focus out of the box", async () => {
  const user = userEvent.setup();
  const width = widenToReadingPane();
  const reads = ownAnsweredAskThread();
  const { queryClient, unmount } = renderInbox(buildInboxPath({ item: "reply:ask-done" }));
  try {
    const { box, pane } = await reads.change(user);

    await reads.leave(queryClient);
    expect(rowIds()).toEqual([NEXT]);
    expect(screen.getByTestId("inbox-pane")).toBe(pane);
    expect(within(pane).getByLabelText("Your answer")).toBe(box);
    expect(box).toHaveValue("Ship it. Hold the rest.");
    expect(screen.getByText(LEFT_LINE).getAttribute("role")).toBe("status");
  } finally {
    unmount();
    width();
    reads.restore();
  }
});

test("beside the list, a focused change with no edits stays when its thread leaves and releases on Cancel", async () => {
  const user = userEvent.setup();
  const width = widenToReadingPane();
  const reads = ownAnsweredAskThread();
  const { queryClient, unmount } = renderInbox(buildInboxPath({ item: "reply:ask-done" }));
  try {
    const pane = await screen.findByTestId("inbox-pane");
    await user.click(await within(pane).findByRole("button", { name: "Change answer" }));
    const box = await within(pane).findByLabelText("Your answer");
    await user.click(box);
    await reads.leave(queryClient);
    expect(within(pane).getByLabelText("Your answer")).toBe(box);
    expect(box).toHaveFocus();
    await user.keyboard("{End}o");
    expect(box).toHaveValue("Ship it.o");
    await user.click(within(pane).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(selectedIds()).toEqual([NEXT]));
  } finally {
    unmount();
    width();
    reads.restore();
  }
});

test("beside the list, an answered question's thread kept for a change of its recorded answer lets the column move on once the reader cancels the change", async () => {
  const user = userEvent.setup();
  const width = widenToReadingPane();
  const reads = ownAnsweredAskThread();
  const { queryClient, unmount } = renderInbox(buildInboxPath({ item: "reply:ask-done" }));
  try {
    const { pane } = await reads.change(user);
    await reads.leave(queryClient);
    expect(screen.getByTestId("inbox-pane")).toBe(pane);

    await user.click(within(pane).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(selectedIds()).toEqual([NEXT]));
    expect(within(screen.getByTestId("inbox-pane")).getByTestId(`ask-${NEXT}`)).toBeTruthy();
    expect(screen.queryByText(LEFT_LINE)).toBeNull();
  } finally {
    unmount();
    width();
    reads.restore();
  }
});

test("beside the list, Cancel of a change pressed from the keyboard in an answered question's thread that a written reply still keeps hands the focus to its Change answer", async () => {
  const user = userEvent.setup();
  const width = widenToReadingPane();
  const reads = ownAnsweredAskThread();
  const { queryClient, unmount } = renderInbox(buildInboxPath({ item: "reply:ask-done" }));
  try {
    const first = await screen.findByTestId("inbox-pane");
    const reply = await within(first).findByRole("textbox", { name: "Reply" });
    await user.click(reply);
    await user.keyboard("Hold for review");
    act(() => reply.blur());
    const { pane } = await reads.change(user);
    await reads.leave(queryClient);
    expect(screen.getByTestId("inbox-pane")).toBe(pane);
    const cancel = within(pane).getByRole("button", { name: "Cancel" });
    act(() => cancel.focus());

    await user.keyboard("{Enter}");
    await waitFor(() => expect(within(pane).queryByLabelText("Your answer")).toBeNull());
    await afterFrameAndTasks();
    expect({
      address: address(),
      cancel: cancel.isConnected,
      onChangeAnswer: onChangeAnswer(),
      reply: within(pane).getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" }).value,
    }).toEqual({
      address: buildInboxPath({ item: "reply:ask-done" }),
      cancel: false,
      onChangeAnswer: true,
      reply: "Hold for review",
    });
  } finally {
    act(() => {
      clearReplyDraft("ask-done", "Hold for review");
    });
    unmount();
    width();
    reads.restore();
  }
});

test("beside the list, an answered question's thread kept for the reply typed in its box, whose box another session's reopening takes away, leaves the focus on the body and scrolls nothing", async () => {
  const user = userEvent.setup();
  const width = widenToReadingPane();
  const reads = ownAnsweredAskThread();
  const { queryClient, unmount } = renderInbox(buildInboxPath({ item: "reply:ask-done" }));
  const scrolls: WatchedScroll[] = [];
  let stopWatching = () => {};
  try {
    const pane = await screen.findByTestId("inbox-pane");
    const box = await within(pane).findByRole("textbox", { name: "Reply" });
    await user.click(box);
    await user.keyboard("Raise it");
    await reads.leave(queryClient);
    expect(rowIds()).toEqual([NEXT]);
    expect(screen.getByTestId("inbox-pane")).toBe(pane);
    expect(box).toHaveFocus();

    stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
    await reads.reopen(queryClient);
    expect({
      box: box.isConnected,
      kept: screen.getByTestId("inbox-pane") === pane,
      onBody: document.activeElement === document.body,
      scrolls,
    }).toEqual({ box: false, kept: true, onBody: true, scrolls: [] });
  } finally {
    stopWatching();
    unmount();
    width();
    reads.restore();
  }
});

test("beside the list, the reader's own Dismiss from the column's head takes an answered question's thread out while a change of its recorded answer is open, and the next row is selected", async () => {
  const user = userEvent.setup();
  const width = widenToReadingPane();
  const reads = ownAnsweredAskThread();
  const settle = Promise.withResolvers<{ dismissed: number }>();
  const dismisses = answerInboxDismisses().mockReturnValue(settle.promise);
  const { unmount } = renderInbox(buildInboxPath({ item: "reply:ask-done" }));
  try {
    const { pane } = await reads.change(user);
    await user.click(within(pane).getByRole("button", { name: /^Dismiss/ }));
    await waitFor(() => expect(dismisses).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(rowIds()).toEqual([NEXT]));
    await waitFor(() => expect(selectedIds()).toEqual([NEXT]));
    const next = screen.getByTestId("inbox-pane");
    expect(within(next).getByTestId(`ask-${NEXT}`)).toBeTruthy();
    expect(within(next).queryByRole("button", { name: "Cancel" })).toBeNull();
    expect(screen.queryByText(LEFT_LINE)).toBeNull();
  } finally {
    await act(async () => {
      settle.resolve({ dismissed: 1 });
    });
    unmount();
    width();
    dismisses.mockRestore();
    reads.restore();
  }
});

async function sendReply(
  user: UserEvent,
  reads: ReturnType<typeof threadAboveAsk>
): Promise<HTMLElement> {
  const box = await reads.open(user);
  await user.click(box);
  await user.keyboard("Raise it");
  const pane = screen.getByTestId("inbox-pane");
  await user.click(within(pane).getByRole("button", { name: "Send" }));
  await waitFor(() => expect(reads.createComment).toHaveBeenCalledTimes(1));
  return pane;
}

async function refusalKept(user: UserEvent, pane: HTMLElement): Promise<void> {
  expect(rowIds()).toEqual([NEXT]);
  expect(screen.getByTestId("inbox-pane")).toBe(pane);
  expect(within(pane).getByRole("alert").textContent).toContain("Dispatch refused this reply.");
  const box = within(pane).getByRole("textbox", { name: "Reply" });
  expect(box).toHaveValue("Raise it");
  expect(screen.getByText(LEFT_LINE).getAttribute("role")).toBe("status");
  const at = address();
  await user.click(box);
  await user.keyboard("{End}o");
  expect(box).toHaveValue("Raise ito");
  expect(address()).toBe(at);
}

test("beside the list, a thread that leaves the Inbox while its Send is out says it left, and keeps the box, the words and the refusal once Dispatch refuses the Send", async () => {
  const user = userEvent.setup();
  const width = widenToReadingPane();
  const reads = threadAboveAsk();
  const { queryClient, unmount } = renderInbox();
  try {
    const pane = await sendReply(user, reads);
    await reads.leave(queryClient);
    expect(rowIds()).toEqual([NEXT]);
    expect(screen.getByTestId("inbox-pane")).toBe(pane);
    expect(screen.getByText(LEFT_LINE).getAttribute("role")).toBe("status");
    expect(within(pane).queryByRole("button", { name: /^Dismiss/ })).toBeNull();

    await reads.refuse(queryClient);
    await refusalKept(user, pane);
  } finally {
    unmount();
    width();
    reads.restore();
  }
});

test("beside the list, a thread whose Send Dispatch refuses in the commit of the read that leaves it out keeps the box, the words and the refusal", async () => {
  const user = userEvent.setup();
  const width = widenToReadingPane();
  const reads = threadAboveAsk();
  const { queryClient, unmount } = renderInbox();
  try {
    const pane = await sendReply(user, reads);
    await reads.refuse(queryClient, true);
    await refusalKept(user, pane);
  } finally {
    unmount();
    width();
    reads.restore();
  }
});

test.each(["listed", "kept"] as const)(
  "beside the list, Discard draft of a stopped Send pressed from the keyboard in a comment thread %s in the column hands the focus to the thread box's field",
  async (where) => {
    const user = userEvent.setup();
    const width = widenToReadingPane();
    const reads = threadAboveAsk();
    const client = new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    });
    await stopSend(
      client,
      threadSendKey("comment-1"),
      sentRequest("Raise it", {
        actor: { id: "bob", kind: "user" },
        excerpt: "",
        id: "comment-1",
        parentKind: "comment",
      }),
      [reads.createComment]
    );
    const { unmount } = renderInbox(buildInboxPath({ item: THREAD }), { client });
    try {
      const pane = await screen.findByTestId("inbox-pane");
      const discard = await within(pane).findByRole("button", { name: "Discard draft" });
      expect(within(pane).getByRole("textbox", { name: "Reply" })).toHaveValue("Raise it");
      if (where === "kept") {
        await reads.leave(client);
        expect(screen.getByText(LEFT_LINE).getAttribute("role")).toBe("status");
      }
      expect(rowIds()).toEqual(where === "kept" ? [NEXT] : [THREAD, NEXT]);
      act(() => discard.focus());

      await user.keyboard("{Enter}");
      await waitFor(() => expect(discard.isConnected).toBe(false));
      await afterFrameAndTasks();
      const field = within(pane).getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
      expect({
        draft: field.value,
        refusal: within(pane).queryByRole("alert") !== null,
        shown: screen.getByTestId("inbox-pane") === pane,
      }).toEqual({ draft: "", refusal: false, shown: true });
      expect({
        onBody: document.activeElement === document.body,
        onField: document.activeElement === field,
      }).toEqual({ onBody: false, onField: true });
    } finally {
      unmount();
      width();
      reads.restore();
    }
  }
);

function askRefusalKept(pane: HTMLElement): void {
  expect(rowIds()).toEqual([NEXT]);
  expect(screen.getByTestId("inbox-pane")).toBe(pane);
  expect(within(pane).getByRole("alert").textContent).toContain("Dispatch refused this reply.");
  expect(within(pane).getByRole("textbox", { name: "Reply" })).toHaveValue("Raise it");
  expect(screen.getByText(LEFT_LINE).getAttribute("role")).toBe("status");
}

test("beside the list, an answered ask's thread that leaves the Inbox while its Reply is out keeps the box, the words and the refusal once Dispatch refuses the Reply", async () => {
  const user = userEvent.setup();
  const width = widenToReadingPane();
  const reads = ownAnsweredAskThread();
  const { queryClient, unmount } = renderInbox(buildInboxPath({ item: "reply:ask-done" }));
  try {
    const pane = await reads.sendReply(user);
    await reads.leave(queryClient);
    expect(rowIds()).toEqual([NEXT]);
    expect(screen.getByTestId("inbox-pane")).toBe(pane);
    expect(screen.getByText(LEFT_LINE).getAttribute("role")).toBe("status");

    await reads.refuse(queryClient);
    askRefusalKept(pane);
  } finally {
    unmount();
    width();
    reads.restore();
  }
});

test("beside the list, an answered ask's thread whose Reply Dispatch refuses in the commit of the read that leaves it out keeps the box, the words and the refusal", async () => {
  const user = userEvent.setup();
  const width = widenToReadingPane();
  const reads = ownAnsweredAskThread();
  const { queryClient, unmount } = renderInbox(buildInboxPath({ item: "reply:ask-done" }));
  try {
    const pane = await reads.sendReply(user);
    await reads.refuse(queryClient, true);
    askRefusalKept(pane);
  } finally {
    unmount();
    width();
    reads.restore();
  }
});

test("beside the list, an answered question's own row whose Change answer Save Dispatch refuses after the row left keeps the column, the form and the refusal", async () => {
  const user = userEvent.setup();
  const width = widenToReadingPane();
  const open = inboxIssue(NEXT, "CORE-2", "Which format?");
  const settled = issueAsk({
    answer: { at: "2026-09-11T03:00:00Z", selected: [], text: "Ship it.", user: "alice" },
    id: "ask-done",
    issue: { assignee: "alice", key: "CORE-3", title: "CORE-3 title" },
    issue_key: "CORE-3",
    question: "Which approach?",
    state: "answered",
  });
  let served = [settled, open];
  const saved = Promise.withResolvers<Ask>();
  const save = answerAskAnswers().mockReturnValue(saved.promise);
  const mocks = [
    spyOn(api, "getInbox").mockImplementation(async () => served),
    mockAskReads([settled, open]),
    mockIssueReads(),
    save,
  ];
  const { queryClient, unmount } = renderInbox(buildInboxPath({ item: "ask-done" }));
  try {
    const pane = await screen.findByTestId("inbox-pane");
    await user.click(await within(pane).findByRole("button", { name: "Change answer" }));
    const box = await within(pane).findByLabelText("Your answer");
    await user.click(box);
    await user.keyboard("{End} Hold the rest.");
    await user.click(within(pane).getByRole("button", { name: "Save answer" }));
    await waitFor(() => expect(save).toHaveBeenCalledTimes(1));

    served = [open];
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    await afterFrameAndTasks();
    await act(async () => {
      saved.reject(new ApiError(400, { error: "Dispatch refused this answer." }));
      await saved.promise.catch(() => {});
    });
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    await afterFrameAndTasks();

    expect(rowIds()).toEqual([NEXT]);
    expect(screen.getByTestId("inbox-pane")).toBe(pane);
    expect(within(pane).getByLabelText("Your answer")).toBe(box);
    expect(box).toHaveValue("Ship it. Hold the rest.");
    expect(within(pane).getByRole("alert").textContent).toContain("Dispatch refused this answer.");
    expect(screen.getByText(LEFT_LINE).getAttribute("role")).toBe("status");
  } finally {
    unmount();
    width();
    for (const mock of mocks) mock.mockRestore();
  }
});

const REPLY_READ_WAIT = { onTimeout: (error: Error) => error };

function replyReadPage(done = false) {
  const ask = inboxIssue(NEXT, "CORE-2", "Which format?");
  const replies: MyRepliesResponse = {
    as_of: "2026-10-12T02:00:00Z",
    limit: 50,
    offset: 0,
    rows: [replyRow("private-reply", done ? { dismissed_at: "2026-10-12T01:00:00Z" } : {})],
    total: 1,
  };
  const answers = answersPage([answerEntry({ ask_id: "private-answer" })]);
  let readReplies = () => Promise.resolve(replies);
  let readAnswers = () => Promise.resolve(answers);
  let replyReads = 0;
  let answerReads = 0;
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(done ? [] : [ask]);
  const mocks = [
    getInbox,
    mockAskReads([ask]),
    mockIssueReads(),
    mockCommentThreadReads([]),
    spyOn(api, "listMyReplies").mockImplementation((page) => {
      if (page.state !== (done ? "dismissed" : "inbox")) {
        return Promise.resolve({ ...replies, rows: [], total: 0 });
      }
      replyReads += 1;
      return readReplies();
    }),
    spyOn(api, "listMyAnswers").mockImplementation(() => {
      answerReads += 1;
      return readAnswers();
    }),
    spyOn(api, "listMyAgreements").mockResolvedValue({
      limit: 200,
      offset: 0,
      rows: [],
      total: 0,
    }),
  ];
  const width = widenToReadingPane();
  const laid = done ? layDismissedRows("inbox-list", false) : undefined;
  const client = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const page = renderInbox(
    done ? "/?show=done&group=none" : `/?item=${NEXT}&assignee=everyone&group=none`,
    { client, main: true }
  );
  return {
    ...page,
    answers,
    getInbox,
    reads: (source: "answers" | "replies") => (source === "answers" ? answerReads : replyReads),
    replies,
    setAnswers: (read: () => Promise<MyAnswersResponse>) => {
      readAnswers = read;
    },
    setReplies: (read: () => Promise<MyRepliesResponse>) => {
      readReplies = read;
    },
    restore: () => {
      page.unmount();
      client.clear();
      laid?.();
      width();
      for (const mock of mocks) mock.mockRestore();
    },
  };
}

function replyFailureLine(words: string): HTMLElement {
  const line = screen.queryAllByRole("alert").find((alert) => alert.textContent?.includes(words));
  if (line === undefined) throw new Error(`No reply read alert says ${words}`);
  return line;
}

test.each([
  ["current questions", "refusal", false, true],
  ["unanswered questions", "refusal", true, true],
  ["current questions", "no answer", false, false],
  ["unanswered questions", "no answer", true, false],
] as const)(
  "reply access: %s and %s keep the correct rows through Retry and recovery",
  async (_questions, _ending, asksDown, refused) => {
    const page = replyReadPage();
    const user = userEvent.setup();
    try {
      await waitFor(
        () => expect(rowIds().includes("reply:private-reply")).toBe(true),
        REPLY_READ_WAIT
      );
      page.setReplies(() => Promise.reject(refused ? refusal() : noAnswer()));
      await act(() => page.queryClient.refetchQueries({ queryKey: inboxThreadsQuery().queryKey }));
      if (asksDown) {
        page.getInbox.mockRejectedValue(noAnswer());
        await act(() => page.queryClient.refetchQueries({ queryKey: inboxQuery().queryKey }));
      }
      expect({
        failed: screen
          .queryAllByRole("alert")
          .some((line) =>
            line.textContent?.includes(
              refused ? "Could not load your inbox." : "Could not refresh your inbox."
            )
          ),
        privateRow: rowIds().includes("reply:private-reply"),
      }).toEqual({ failed: true, privateRow: !refused });
      expect(rowIds().includes(NEXT)).toBe(!refused);
      if (refused) {
        page.setReplies(() => Promise.reject(noAnswer()));
        await act(() =>
          page.queryClient.refetchQueries({ queryKey: inboxThreadsQuery().queryKey })
        );
        expect(rowIds()).toEqual([]);
      } else {
        expect(screen.queryAllByText("Could not load your replies.").length).toBe(0);
      }
      const words = refused ? "Could not load your inbox." : "Could not refresh your inbox.";
      const retry = within(replyFailureLine(words)).queryByRole("button", { name: "Retry" });
      expect(retry !== null).toBe(true);
      if (retry === null) throw new Error("The replies read has no Retry");
      const recovery = Promise.withResolvers<MyRepliesResponse>();
      const questions = Promise.withResolvers<InboxRow[]>();
      page.setReplies(() => recovery.promise);
      if (asksDown || refused) page.getInbox.mockReturnValue(questions.promise);
      const before = page.reads("replies");
      act(() => retry.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(page.reads("replies")).toBe(before + 1), REPLY_READ_WAIT);
      expect({
        held: retry.getAttribute("aria-disabled"),
        disabled: retry.hasAttribute("disabled"),
        focused: document.activeElement === retry,
        words: retry.textContent,
      }).toEqual({ held: "true", disabled: false, focused: true, words: "Retrying…" });
      await user.keyboard("{Enter}");
      expect(page.reads("replies")).toBe(before + 1);
      await act(async () => recovery.resolve(page.replies));
      if (asksDown && !refused) {
        expect(retry.isConnected).toBe(true);
        expect(document.activeElement === retry).toBe(true);
      }
      await act(async () => questions.resolve([inboxIssue(NEXT, "CORE-2", "Which format?")]));
      await waitFor(
        () => expect(rowIds().includes("reply:private-reply")).toBe(true),
        REPLY_READ_WAIT
      );
      await waitFor(() => expect(retry.isConnected).toBe(false), REPLY_READ_WAIT);
      expect(rowIds().includes(NEXT)).toBe(true);
    } finally {
      page.restore();
    }
  }
);

test("reply access: a refused loaded row cannot survive the pointer press that holds its old position", async () => {
  const page = replyReadPage();
  const user = userEvent.setup();
  try {
    await waitFor(
      () => expect(rowIds().includes("reply:private-reply")).toBe(true),
      REPLY_READ_WAIT
    );
    const row = shortRow("reply:private-reply");
    await user.pointer({ keys: "[MouseLeft>]", target: row });
    page.setReplies(() => Promise.reject(refusal()));
    await act(() => page.queryClient.refetchQueries({ queryKey: inboxThreadsQuery().queryKey }));
    expect(rowIds()).toEqual([]);
    await user.pointer({ keys: "[/MouseLeft]", target: document.body });
    expect(rowIds()).toEqual([]);
  } finally {
    page.restore();
  }
});

test.each([
  ["Blocked on you", "button", /^Blocked on you/, "link", "Every agent"],
  ["one agent's questions", "link", "One agent", "link", "Every agent"],
  ["Done", "button", "Done", "button", "Done"],
] as const)(
  "reply access: a thread kept beside the list while the reader chooses %s leaves the column once its refresh is refused, and the typed reply is there when access returns",
  async (_filter, role, narrowed, wayBack, back) => {
    const user = userEvent.setup();
    const width = widenToReadingPane();
    const reads = threadAboveAsk();
    const client = new DispatchQueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    });
    const { unmount } = renderInbox("/", {
      beside: (
        <>
          <Link to={buildInboxPath({ agent: "session-1", item: THREAD })}>One agent</Link>
          <Link to={buildInboxPath({ item: THREAD })}>Every agent</Link>
        </>
      ),
      client,
      main: true,
    });
    const drawn = () => ({
      box: screen.queryAllByRole("textbox", { name: "Reply" }).length,
      send: screen.queryAllByRole("button", { name: "Send" }).length,
      text: screen.queryAllByText("The retry budget is too small.").length,
    });
    try {
      const box = await reads.open(user);
      await user.click(box);
      await user.keyboard("Raise it");
      const refresh = Promise.withResolvers<MyRepliesResponse>();
      reads.listMyReplies.mockReturnValueOnce(refresh.promise);
      act(() => void client.refetchQueries({ queryKey: inboxThreadsQuery().queryKey }));

      await user.click(screen.getByRole(role, { name: narrowed }));
      await waitFor(() => expect(rowIds()).not.toContain(THREAD));
      expect(drawn()).toEqual({ box: 1, send: 1, text: 1 });
      expect(box).toHaveValue("Raise it");

      await act(async () => refresh.reject(refusal()));
      await afterFrameAndTasks();
      expect(drawn()).toEqual({ box: 0, send: 0, text: 0 });

      await user.click(await screen.findByRole(wayBack, { name: back }));
      const again = await reads.open(user);
      expect(drawn()).toEqual({ box: 1, send: 1, text: 1 });
      expect(again).toHaveValue("Raise it");
    } finally {
      unmount();
      client.clear();
      width();
      reads.restore();
    }
  }
);

test.each([
  ["answers", "refusal", true],
  ["dismissed", "refusal", true],
  ["answers", "no answer", false],
  ["dismissed", "no answer", false],
] as const)(
  "Done reply access: %s with %s keeps only readable source rows and recovers through Retry",
  async (source, _ending, refused) => {
    const page = replyReadPage(true);
    const user = userEvent.setup();
    const failedId = source === "answers" ? "private-answer" : "reply:private-reply";
    const otherId = source === "answers" ? "reply:private-reply" : "private-answer";
    const queryKey =
      source === "answers" ? myAnswersQuery().queryKey : dismissedThreadsQuery().queryKey;
    const reads = source === "answers" ? "answers" : "replies";
    const fail = () => Promise.reject(refused ? refusal() : noAnswer());
    try {
      await waitFor(
        () => expect([...rowIds()].sort()).toEqual(["private-answer", "reply:private-reply"]),
        REPLY_READ_WAIT
      );
      if (source === "answers") page.setAnswers(fail);
      else page.setReplies(fail);
      await act(() => page.queryClient.refetchQueries({ queryKey }));
      expect(rowIds().includes(failedId)).toBe(!refused);
      expect(rowIds().includes(otherId)).toBe(true);
      const words = refused
        ? source === "answers"
          ? "Could not load your answers"
          : "Could not load your dismissed threads"
        : "Could not refresh your inbox.";
      expect(screen.queryAllByRole("alert").some((line) => line.textContent?.includes(words))).toBe(
        true
      );
      if (refused) {
        if (source === "answers") page.setAnswers(() => Promise.reject(noAnswer()));
        else page.setReplies(() => Promise.reject(noAnswer()));
        await act(() => page.queryClient.refetchQueries({ queryKey }));
        expect(rowIds().includes(failedId)).toBe(false);
      }
      const retry = within(replyFailureLine(words)).queryByRole("button", { name: "Retry" });
      expect(retry !== null).toBe(true);
      if (retry === null) throw new Error("The Done source read has no Retry");
      const recovery = Promise.withResolvers<void>();
      if (source === "answers") {
        page.setAnswers(async () => {
          await recovery.promise;
          return page.answers;
        });
      } else {
        page.setReplies(async () => {
          await recovery.promise;
          return page.replies;
        });
      }
      const before = page.reads(reads);
      act(() => retry.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(page.reads(reads)).toBe(before + 1), REPLY_READ_WAIT);
      expect({
        held: retry.getAttribute("aria-disabled"),
        disabled: retry.hasAttribute("disabled"),
        focused: document.activeElement === retry,
      }).toEqual({ held: "true", disabled: false, focused: true });
      await user.keyboard("{Enter}");
      expect(page.reads(reads)).toBe(before + 1);
      await act(async () => recovery.resolve());
      await waitFor(
        () => expect([...rowIds()].sort()).toEqual(["private-answer", "reply:private-reply"]),
        REPLY_READ_WAIT
      );
      await waitFor(() => expect(retry.isConnected).toBe(false), REPLY_READ_WAIT);
    } finally {
      page.restore();
    }
  }
);

const EARLIER_REPLY = "The orders table needs it.";
const SENT_REPLY = "Which migration needs the extra week?";

const OPTIONS: Partial<InboxRow> = { options: [{ label: "Ship" }, { label: "Hold" }] };
const APPROVAL: Partial<InboxRow> = {
  approval: {
    artifact_id: "artifact-1",
    documents: null,
    name: "spec.md",
    requested_version: 4,
    version: 4,
  },
  approval_artifact: { name: "spec.md", primary: true, project: "CORE", slug: "spec" },
  kind: "approval",
};

const APPROVED_VERSION = {
  authors: [],
  created_at: "2026-09-11T00:00:00Z",
  named: false,
  number: 4,
  summary: null,
};

const APPROVED_DOCUMENT: Artifact = {
  approval: { carries_version: null, latest_version: 4, state: "awaiting" },
  created_at: "2026-09-11T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-1",
  issue_key: "CORE-1",
  kind: "doc",
  name: "spec.md",
  primary: true,
  project: "CORE",
  ref_key: "CORE-1/spec",
  session_id: null,
  slug: "spec",
  versions: [APPROVED_VERSION],
};

const INLINE_REPLIES = [
  {
    place: "a question in the reading pane",
    box: "Ask a question back",
    of: OPTIONS,
    pane: true,
    send: "Ask back",
  },
  {
    place: "an approval request in the reading pane",
    box: "Note (optional)",
    of: APPROVAL,
    pane: true,
    send: "Reply",
  },
  {
    place: "a question's card in the drawer",
    box: "Ask a question back",
    of: OPTIONS,
    pane: false,
    send: "Ask back",
  },
];

const INLINE_REPLY_ENDINGS = [
  { ends: "gets no answer", ending: noAnswer },
  { ends: "is refused", ending: refusal },
];

function inlineReplies({
  earlier,
  of,
  pane,
  readAtOnce = false,
}: {
  earlier: readonly string[];
  of: Partial<InboxRow>;
  pane: boolean;
  readAtOnce?: boolean;
}) {
  const row = inboxIssue("ask-a", "CORE-1", "Which approach?", of);
  const threadOf = (bodies: readonly string[]) => ({
    ...row.thread,
    replies: bodies.map((body) => ({ ...postedComment("CORE-1", row.id, body), id: body })),
  });
  const ask = { ...row, thread: threadOf(earlier) };
  let read: () => Promise<AskRead> = () => Promise.reject(noAnswer());
  const client = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const getAsk = spyOn(api, "getAsk").mockImplementation(() => read());
  const mocks = [
    getAsk,
    spyOn(api, "getInbox").mockImplementation(async () => {
      if (readAtOnce) markPendingAskThreadInvalidation(client, ask.id);
      return [ask];
    }),
    spyOn(api, "getArtifactWithVersions").mockResolvedValue(APPROVED_DOCUMENT),
    spyOn(api, "getArtifactVersion").mockResolvedValue({
      ...APPROVED_VERSION,
      markdown: "The spec.\n",
    }),
    mockIssueReads(),
    answerIssueComments().mockResolvedValue(postedComment("CORE-1", ask.id, SENT_REPLY)),
  ];
  const width = pane ? widenToReadingPane() : undefined;
  const stopFixup = emulateChromiumFocusFixup();
  const drawn = () => ({
    earlier: screen.queryAllByText(EARLIER_REPLY).length,
    failed: screen.queryAllByText("Could not load the replies.").length,
    old: screen.queryAllByText("Could not refresh the replies. Showing what was last loaded.")
      .length,
    sent: screen.queryAllByText(SENT_REPLY).length,
  });
  const settled = async () => {
    await waitFor(
      () =>
        expect(client.getQueryState(["ask-thread", ask.id])).toMatchObject({
          fetchStatus: "idle",
          status: "error",
        }),
      REPLY_READ_WAIT
    );
    await afterFrameAndTasks();
  };
  return {
    drawn,
    failWith: (ending: () => ApiError) => {
      read = () => Promise.reject(ending());
    },
    open: async () => {
      renderInbox("/?group=none", { client, main: true, pane });
      await waitFor(() => expect(rowIds()).toEqual([ask.id]));
      if (!pane) return shortRow(ask.id);
      const column = await screen.findByTestId("inbox-pane");
      if (of.kind === "approval") await within(column).findByText("The spec.", {}, REPLY_READ_WAIT);
      return column;
    },
    restore: () => {
      cleanup();
      client.clear();
      stopFixup();
      width?.();
      for (const mock of mocks) mock.mockRestore();
    },
    readAgainInVain: async (words: string) => {
      const line = replyFailureLine(words);
      expect(within(line).queryByRole("button", { name: "Retry" })).toBeNull();
      const { activeElement } = document;
      await act(() => client.refetchQueries({ queryKey: ["ask-thread", ask.id] }));
      await settled();
      expect(within(line).getByRole("button", { name: "Retry" })).toBeVisible();
      expect(document.activeElement).toBe(activeElement);
    },
    retryInVain: async (user: UserEvent, words: string) => {
      const retry = within(replyFailureLine(words)).getByRole("button", { name: "Retry" });
      const before = getAsk.mock.calls.length;
      act(() => retry.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(getAsk).toHaveBeenCalledTimes(before + 1), REPLY_READ_WAIT);
      await settled();
      expect(focusedName(retry, "Retry")).toBe("Retry");
    },
    retryUntilRead: async (
      user: UserEvent,
      place: HTMLElement,
      words: string,
      bodies: readonly string[]
    ) => {
      const retry = within(replyFailureLine(words)).getByRole("button", { name: "Retry" });
      const recovery = Promise.withResolvers<AskRead>();
      read = () => recovery.promise;
      const before = getAsk.mock.calls.length;
      act(() => retry.focus());
      await user.keyboard("{Enter}");
      await afterFrameAndTasks();
      expect({
        focused: focusedName(retry, "Retry"),
        held: retry.getAttribute("aria-disabled"),
        words: retry.textContent,
      }).toEqual({ focused: "Retry", held: "true", words: "Retrying…" });
      await user.keyboard("{Enter}");
      expect(getAsk).toHaveBeenCalledTimes(before + 1);
      await act(async () => recovery.resolve({ ask: row, ...threadOf(bodies) }));
      await afterFrameAndTasks();
      expect(retry.isConnected).toBe(false);
      expect(place.contains(document.activeElement), document.activeElement?.tagName).toBe(true);
    },
    settled,
  };
}

test.each(
  INLINE_REPLIES.flatMap((inline) =>
    INLINE_REPLY_ENDINGS.flatMap((read) => [
      { ...inline, ...read, earlier: [EARLIER_REPLY], held: "replies" },
      { ...inline, ...read, earlier: [], held: "no replies" },
    ])
  )
)(
  "inline replies: $place with $held says so in one line when the read after a send $ends, with a Retry once a read has got no answer, until a read answers",
  async ({ box, earlier, ending, of, pane, send }) => {
    const user = userEvent.setup();
    const page = inlineReplies({ earlier, of, pane });
    try {
      const place = await page.open();
      await user.click(await within(place).findByRole("textbox", { name: box }));
      await user.paste(SENT_REPLY);
      expect(page.drawn().earlier).toBe(earlier.length);
      page.failWith(ending);
      await user.click(within(place).getByRole("button", { name: send }));
      await page.settled();
      const failed =
        ending === refusal
          ? { earlier: 0, failed: 1, old: 0, sent: 0 }
          : { earlier: earlier.length, failed: 0, old: 1, sent: 0 };
      expect(page.drawn()).toEqual(failed);

      const words =
        ending === refusal ? "Could not load the replies." : "Could not refresh the replies.";
      page.failWith(noAnswer);
      if (ending === refusal) await page.readAgainInVain(words);
      await page.retryInVain(user, words);
      expect(page.drawn()).toEqual(failed);

      await page.retryUntilRead(user, place, words, [...earlier, SENT_REPLY]);
      expect(page.drawn()).toEqual({ earlier: earlier.length, failed: 0, old: 0, sent: 1 });
    } finally {
      page.restore();
    }
  }
);

test.each(
  INLINE_REPLIES.flatMap((inline) => INLINE_REPLY_ENDINGS.map((read) => ({ ...inline, ...read })))
)(
  "inline replies: $place whose first read $ends shows the error in place of its replies, with a Retry once a read has got no answer, until a read answers",
  async ({ ending, of, pane }) => {
    const user = userEvent.setup();
    const page = inlineReplies({ earlier: [EARLIER_REPLY], of, pane, readAtOnce: true });
    page.failWith(ending);
    try {
      const place = await page.open();
      await page.settled();
      expect(page.drawn()).toEqual({ earlier: 0, failed: 1, old: 0, sent: 0 });
      if (ending === refusal) {
        page.failWith(noAnswer);
        await page.readAgainInVain("Could not load the replies.");
      }
      await page.retryUntilRead(user, place, "Could not load the replies.", [EARLIER_REPLY]);
      expect(page.drawn()).toEqual({ earlier: 1, failed: 0, old: 0, sent: 0 });
    } finally {
      page.restore();
    }
  }
);
