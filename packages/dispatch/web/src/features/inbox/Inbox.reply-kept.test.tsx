/**
 * A thread whose row leaves the Inbox while the reader writes a reply in its box: Dispatch takes a
 * thread out of the Inbox when the reader dismisses it in another tab or on another device, or
 * answers or declines its ask there. The reading column, or the reading view below its width,
 * keeps the thread while its box holds words the reader has not sent or holds the focus
 * (`paneRow` in `pane-selection.ts`), so the box, the words and the focus stay, the reader's next
 * letters land in the box rather than on the Inbox's single-key bindings, and the page says the
 * thread left the view, in that view's words. A thread with nothing typed and no focus in its box
 * leaves the column with its row, as every other row does, and a kept thread lets the column move
 * on once the reply is sent or the reader picks another row.
 */
import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { graphNode } from "../../__tests__/graph-fixture";
import { type WatchedScroll, watchScrolls } from "../../__tests__/scroll-box";
import {
  answerAskAnswers,
  answerInboxDismisses,
  answerIssueComments,
} from "../../__tests__/send-answers";
import { sentRequest, stopSend } from "../../__tests__/stop-late-write";
import { ApiError, api } from "../../api/client";
import type {
  Ask,
  Comment,
  GraphReferences,
  InboxRow,
  MyRepliesResponse,
  MyReplyRow,
} from "../../api/types";
import { composerNameOf } from "../conversation/composer-names";
import { unsentDraftsOf } from "../conversation/unsent-drafts";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { replyRow } from "../threads/replies-fixture";
import { answersPage } from "./done-fixture";
import {
  installInboxApiMocks,
  issueAsk,
  mockAskReads,
  mockCommentThreadReads,
} from "./inbox-fixture";
import {
  address,
  inboxIssue,
  mockIssueReads,
  onChangeAnswer,
  renderInbox,
  rowIds,
  selectedIds,
  setInboxViewport,
  shortRow,
  widenToReadingPane,
} from "./inbox-page-fixture";
import { buildInboxPath } from "./inbox-route";
import { layDismissedRows } from "./inbox-window-fixture";
import { clearReplyDraft } from "./reply-drafts";
import { threadSendKey } from "./ThreadBody";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, so the file
// loads the engine before its first row.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

const apiMocks = installInboxApiMocks();

const THREAD = "reply:comment-1";
const NEXT = "ask-b";
const LEFT_LINE = "This item left your Inbox.";
const LEFT_DONE = "This item left Done.";

/**
 * Dispatch lists the comment thread `comment-1` (`reply:comment-1`), read, above the ask `ask-b`,
 * with the thread's comments, the ask's thread and the issue reads the column draws. `leave` has
 * every read from then on leave the thread out, as Dispatch reads it once the reader dismissed it
 * elsewhere, and reads the Inbox again; `back` lists it again. A Send in the thread's box waits
 * for `land`, which answers it with the reply and reads the Inbox again.
 */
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
    /** Dispatch refuses the Send that is out. With `leaving`, the read that leaves the thread out
     *  lands in the same commit as the refusal. */
    refuse: async (client: QueryClient, leaving = false) => {
      if (leaving) threadRows = [];
      await act(async () => {
        sent.reject(new ApiError(400, { error: "Dispatch refused this reply." }));
        await sent.promise.catch(() => {});
        if (leaving) await client.invalidateQueries();
      });
      await settle(client);
    },
    /** Waits for both rows and opens the thread's row with a click: its column beside the list,
     *  or its reading view below the column's width. Answers the thread's Reply box. */
    open: async (user: UserEvent): Promise<HTMLElement> => {
      await waitFor(() => expect(rowIds()).toEqual([THREAD, NEXT]));
      await user.click(shortRow(THREAD));
      // The reading column beside the list, else the reading view in its place.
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

    // `o` opens the selected row's page and `e` its title: in the box they are the reader's words.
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

// The words keep it with the focus elsewhere too, as an unsent answer keeps a question; the
// Inbox's `j` from there is the reader moving on, to the row that took the thread's place.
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

// An ask's thread draws the ask's card, whose reply box keeps its words by the ask
// (`reply-drafts.ts`), with the focus out of it here so the words alone keep the thread.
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

// Opened by the address, so neither the reader's pointer nor their focus is on the thread's row,
// which the list holds under the reader's hand (`Inbox.tsx`'s held rows).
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
  ["a tablet", 1024],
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

// The reader's own Dismiss from the column's head takes the thread out as they asked, words in
// its box or not, and the words wait at the thread under its send name (`unsent-drafts.ts`).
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

// In the reading view the bar's hand-off waits for the open row to leave (`readingHandOff`), so
// the commit that drops it is where the reader's own Dismiss must let it go (`leftByReader`).
test("below the column's width, the bar's Dismiss of the open thread whose box holds words hands the reading view on to the next row", async () => {
  const user = userEvent.setup();
  const restoreWidth = setInboxViewport({ width: 1024 });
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
    await user.click(screen.getByRole("button", { name: "Dismiss selected threads" }));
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

// The reader's search hides a thread whose box holds words: the column keeps it for the words, but
// it is still in the Inbox, so its Dismiss stays and the page says nothing left (`subjectLeft`).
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

// A reply Dispatch refused stays in its box as a held send (`held-sends.ts`), not as an unsent
// draft, and the focus is off the box on the Send the reader pressed: the held send alone keeps
// the thread.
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

// An open ask's thread draws the ask's card with its answer box (`AskThreadBody`): an answer
// typed there and not sent keeps the thread as a reply does (`answerDraft`).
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

/**
 * Done (`?show=done`) holding the dismissed comment threads `comment-1` and `comment-9`. `back`
 * puts `comment-1` back into the Inbox, as a reply of someone else's does on Dispatch: from then on
 * the Dismissed read leaves it out and the Inbox read lists it.
 */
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

// In Done the row the reader is on leaves Done, not the Inbox: Dispatch moved it back into the
// Inbox. The page's line names the view it left.
test.each([1440, 1024])(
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
      const shown = screen.queryByTestId("inbox-pane") ?? screen.getByTestId("inbox-reading-view");
      const box = await within(shown).findByRole("textbox", { name: "Reply" });
      await user.click(box);
      await user.keyboard("Raise it");
      expect(within(shown).getByRole("button", { name: /^Move to Inbox/ })).toBeTruthy();

      await reads.back(queryClient);
      expect(rowIds()).toEqual(["reply:comment-9"]);
      expect(within(shown).getByRole("textbox", { name: "Reply" })).toBe(box);
      expect(box).toHaveFocus();
      expect(box).toHaveValue("Raise it");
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

// Below the column's width a row that leaves on its own closes its reading view and the page says
// so (`onOpenRowLeft`): in Done, that it left Done.
test("in Done at 1024 px, a dismissed thread opened with nothing typed closes its reading view when it goes back into the Inbox, and the page says it left Done", async () => {
  const restoreWidth = setInboxViewport({ width: 1024 });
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

// The drawer draws every thread as a card with its box, and holds the card the reader's focus is
// in after its thread left the Inbox (`Inbox.tsx`'s held rows): the card draws Open alone, no
// Mark read and no Dismiss, and the page says the thread left, as the column and the reading
// view do.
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
    expect(within(card).getByRole("link", { name: "Open" })).toBeTruthy();
    expect(within(card).queryByRole("button", { name: "Mark read" })).toBeNull();
    expect(within(card).queryByRole("button", { name: /^Dismiss/ })).toBeNull();
    expect(screen.getByText(LEFT_LINE).getAttribute("role")).toBe("status");

    await user.keyboard(" now");
    expect(box).toHaveValue("Raise it now");
  } finally {
    unmount();
    reads.restore();
  }
});

// A question's card in the drawer offers Snooze, which defers its row in the Inbox. Held under
// the reader's hand after the question left the Inbox while still open - someone took it, or it
// was snoozed elsewhere - the card draws no Snooze, and the page says it left.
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

// The reader's own Answer takes a question out of the Inbox, and Dispatch may drop it from a read
// before the answer's response: the card is held for that write, which is theirs, so the page
// says nothing left and the card keeps its controls.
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

/**
 * Dispatch lists the open questions `ask-a`, drawn with `first`'s fields, and `ask-b`, and the
 * column or the reading view shows `ask-a` from the address. `leave` has the Inbox read leave
 * `ask-a` out while its own read still says it is open, as once someone else takes it or the
 * reader snoozes it in another tab.
 */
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

// A question kept for the answer typed into it that left the Inbox while still open draws its
// answer form, not a closed state, so nothing in its card says it left: the page says so, and its
// head draws no Snooze, which would defer a row the Inbox no longer lists.
test.each([1440, 1024])(
  "at %i px, an open question kept for the answer typed into it after it left the Inbox draws no Snooze, and the page says it left",
  async (px) => {
    const user = userEvent.setup();
    const restoreWidth = setInboxViewport({ width: px });
    const reads = openQuestions();
    const { queryClient, unmount } = renderInbox("/?group=none&item=ask-a");
    try {
      const shown = await waitFor(
        () => screen.queryByTestId("inbox-pane") ?? screen.getByTestId("inbox-reading-view")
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

// The reader's own Answer takes the question out of the Inbox, and a read may drop it before the
// answer's response: the column holds it for that write, which is theirs, so the page says
// nothing left and the head keeps its Snooze.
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

// The ask card's Referenced by is read once the reader opens it, and a read that failed draws a
// Retry, which the read it sends holds while it is out and which goes once that read lands, the
// question still shown. In a question the column keeps past the list for the answer typed into
// it, that Retry is the reader's own press on what they see, made after the keep began: the
// control's own walk answers its loss, as in a listed question, and the focus goes back to
// Referenced by rather than to the body.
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

/**
 * Dispatch lists the reader's own answered question `ask-done` as a thread row
 * (`reply:ask-done`) above the open question `ask-b`, and the column opens the thread row from the
 * address. `leave` has the replies read leave the thread out, as once the reader dismissed it in
 * another tab, and `reopen` has the ask's read say it is open again, as once another session opens
 * the question again.
 */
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
    /** Opens Change answer in the column and types after the recorded words, then takes the
     *  focus out of the box. Answers the column and the box. */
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
    /** Types the reply in the card's box and presses Reply. Answers the column. */
    sendReply: async (user: UserEvent) => {
      const pane = await screen.findByTestId("inbox-pane");
      const box = await within(pane).findByRole("textbox", { name: "Reply" });
      await user.click(box);
      await user.keyboard("Raise it");
      await user.click(within(pane).getByRole("button", { name: "Reply" }));
      await waitFor(() => expect(reply).toHaveBeenCalledTimes(1));
      return pane;
    },
    /** Dispatch refuses the Reply that is out. With `leaving`, the read that leaves the thread
     *  out lands in the same commit as the refusal. */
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

// The words of a change of a recorded answer are the change form's own, no draft
// (`changeAnswerWords` in `useAskAnswerForm.ts`): the form says only that a change is under way
// (`answer-changes.ts`), and that keeps the thread with the focus out of the box.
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

// A cancelled change leaves nothing under way: the column lets the thread go, as for a row with
// nothing written in it.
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

// A reply written in the thread's box keeps the row too, so Cancel of the change ends only the
// change: the column still shows the thread, and the focus Cancel lost goes to the ask's Change
// answer, the control now at Cancel's place, as Done's column lands it.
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

// The thread's card holds the reply box only while its ask is settled (`takesReply`): another
// session that opens the question again takes the box away from the reader typing in it. No act of
// theirs took it, and no press of theirs is live, so the focus falls to the body and nothing
// scrolls, though the column keeps the thread for the reply under way.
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

// The reader's own Dismiss takes the thread out as they asked, a change open in it or not: the
// change's words are the form's own and go with it, as they do with any row the reader dismisses.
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

/** Types the reply and presses Send in the thread's column, then waits for the Send to go out.
 *  Answers the column. */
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

/** The column still shows the thread after Dispatch refused its Send: the refusal, the words back
 *  in the box, and the page's line; the reader's next letter, once they click the box, lands in it
 *  rather than on the Inbox's `o`, which opens the selected row's page. */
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

// The Send is out when the thread leaves the Inbox: the Send keeps the column, and the page says
// the thread left and draws no Dismiss for it. Dispatch then refuses the Send, which puts the
// words back in the box while the press that made the Send is still live: the column keeps them
// with the refusal, as it keeps any words no send holds.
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

// A Send the reader stopped hands its words back to the box with Discard draft beside the
// refusal, and the reader's own press takes that control off the page with the draft. The box
// stays, so the focus goes to its field rather than to the body, in a listed thread and in one
// the column keeps past the list for the stopped words (`threadSendRefused`).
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

/** The column still shows the answered ask's thread after Dispatch refused its Reply: the
 *  refusal, the words back in the card's box, and the page's line. */
function askRefusalKept(pane: HTMLElement): void {
  expect(rowIds()).toEqual([NEXT]);
  expect(screen.getByTestId("inbox-pane")).toBe(pane);
  expect(within(pane).getByRole("alert").textContent).toContain("Could not post your reply.");
  expect(within(pane).getByRole("textbox", { name: "Reply" })).toHaveValue("Raise it");
  expect(screen.getByText(LEFT_LINE).getAttribute("role")).toBe("status");
}

// An ask's Reply sends from the ask's card, so its words are the ask's draft and its refusal is
// the Inbox's own record (`askSendRefused`), not a held send of the thread's box.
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

// A change is made on the ask's own row in the Inbox too, where its words are the change form's
// and no draft: the row must keep that form, or a refused Save takes the words off the page.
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
    expect(within(pane).getByRole("alert").textContent).toContain("Could not save your answer.");
    expect(screen.getByText(LEFT_LINE).getAttribute("role")).toBe("status");
  } finally {
    unmount();
    width();
    for (const mock of mocks) mock.mockRestore();
  }
});
