import { afterEach, beforeAll, expect, jest, setSystemTime, spyOn, test } from "bun:test";
import type { Ask, Comment, CommentRead, InboxRow, Issue, MyReplyRow } from "@legion/contracts";
import { act, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import { jump, realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks, holdFrames } from "../../__tests__/frames";
import { heldNotDisabled } from "../../__tests__/held-press";
import {
  answerChangeOrders,
  heldOwnSend,
  holdListReads,
  OWN_SEND_SIZES,
  OWN_SEND_TIMINGS,
  type OwnSendSize,
  ownSendThrough,
  PRESS_FOCUSABLE,
  pressOverList,
  viewOwnSendOrders,
} from "../../__tests__/inbox-send-fixture";
import { pickIn } from "../../__tests__/issue-picks";
import { expectKept, noAnswer } from "../../__tests__/kept-page";
import { watchMoves } from "../../__tests__/laid-out-rows";
import { answerMyInbox } from "../../__tests__/network";
import { pressEachControlAtItsOwnPlace } from "../../__tests__/press-places";
import { type WatchedScroll, watchScrolls } from "../../__tests__/scroll-box";
import {
  type AskSnoozeMark,
  answerAskAnswers,
  answerAskDeclines,
  answerAskHandOns,
  answerAskSnoozes,
  answerAskUnsnoozes,
  answerIssueComments,
  answerIssuePatches,
} from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, type IssueCheckInPart } from "../../api/client";
import { askThreadQuery, inboxQuery, inboxThreadsKey, inboxThreadsQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { focusLost, pressMadeIn } from "../../components/focus-place";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { replyRow } from "../threads/replies-fixture";
import { SEND_DEADLINE_MS } from "../writes/keyed-write";
import {
  installInboxApiMocks,
  issueAsk,
  mockAskReads,
  mockCommentThreadReads,
  postedComment,
  threadsAnswer,
} from "./inbox-fixture";
import {
  address,
  handOnFromMenu,
  inboxIssue,
  mockIssueReads,
  mockPeople,
  movableReadingPaneWidth,
  narrowIssueOf,
  PHONE_LAYOUT_WIDTH,
  renderInbox,
  rowIds,
  selectedIds,
  setInboxViewport,
  shortRow,
  soon,
  widenToReadingPane,
} from "./inbox-page-fixture";

pressEachControlAtItsOwnPlace();

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(() => {
  setSystemTime();
});

const mocks = installInboxApiMocks();

test("a later refused Retry of an older question back does not inherit an Answer's success, even at the same clock time", async () => {
  setSystemTime(new Date("2026-09-11T02:00:00Z"));
  const user = userEvent.setup();
  const first = inboxIssue("ask-a", "CORE-1", "Which approach?", {
    options: [{ label: "Ship" }],
  });
  const second = inboxIssue("ask-b", "CORE-2", "Which format?");
  const response = Promise.withResolvers<InboxRow>();
  const refusal = Promise.withResolvers<Comment>();
  const retried = Promise.withResolvers<Comment>();
  const read = Promise.withResolvers<InboxRow[]>();
  const getInbox = spyOn(api, "getInbox")
    .mockResolvedValueOnce([first, second])
    .mockReturnValue(read.promise);
  const getAsk = mockAskReads([first, second]);
  const getIssue = mockIssueReads();
  const answerAsk = answerAskAnswers().mockReturnValue(response.promise);
  const createComment = answerIssueComments()
    .mockReturnValueOnce(refusal.promise)
    .mockReturnValueOnce(retried.promise);
  const { unmount } = renderInbox("/", { pane: false });
  try {
    const card = within(await screen.findByTestId("ask-ask-a"));
    await user.click(card.getByLabelText("Ask a question back"));
    await user.paste("Which shipment?");
    await user.click(card.getByRole("button", { name: "Ask back" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    await act(async () => {
      refusal.reject(new ApiError(400, { error: "Dispatch refused this comment." }));
      await refusal.promise.catch(() => undefined);
    });
    const alert = await card.findByRole("alert");
    expect(alert).toHaveTextContent("Dispatch refused this comment.");
    await user.click(card.getByRole("radio", { name: "Ship" }));
    await user.clear(card.getByLabelText("Your answer"));
    await user.click(card.getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    await act(async () => {
      response.resolve({
        ...first,
        answer: { at: "2026-09-11T03:00:00Z", selected: ["Ship"], text: "", user: "alice" },
        state: "answered",
      });
      await response.promise;
    });
    await waitFor(() => expect(getInbox).toHaveBeenCalledTimes(2));
    await card.findByRole("button", { name: "Answer" });
    const retry = within(alert).getByRole("button", { name: "Retry" });
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(2));
    const field = card.getByLabelText("Your answer");
    act(() => field.focus());
    await act(async () => {
      retried.reject(new ApiError(400, { error: "Dispatch refused this comment again." }));
      await retried.promise.catch(() => undefined);
    });
    await card.findByRole("alert");
    await act(async () => read.resolve([second]));
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(rowIds()).toEqual([first.id, second.id]);
    expect(card.getByRole("alert")).toHaveTextContent("Dispatch refused this comment again.");
    expect(card.getByRole("button", { name: "Retry" })).toBeInTheDocument();
    expect(field).toHaveFocus();
    expect(createComment.mock.calls.map(([issue, input]) => [issue, input])).toEqual([
      ["CORE-1", { ask_id: first.id, body: "Which shipment?" }],
      ["CORE-1", { ask_id: first.id, body: "Which shipment?" }],
    ]);
  } finally {
    unmount();
    createComment.mockRestore();
    answerAsk.mockRestore();
    getAsk.mockRestore();
    getIssue.mockRestore();
    getInbox.mockRestore();
    setSystemTime();
  }
});

test("a live read removes an own Answer's list row before its committed response arrives, but holds the pane's Send and then hands focus on once", async () => {
  const width = movableReadingPaneWidth(1440);
  const user = userEvent.setup();
  const first = inboxIssue("ask-a", "CORE-1", "Which approach?", {
    options: [{ label: "Ship" }],
  });
  const next = inboxIssue("ask-b", "CORE-2", "Which format?");
  let served = [first, next];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads([first, next]);
  const getIssue = mockIssueReads();
  const response = Promise.withResolvers<InboxRow>();
  const answerAsk = answerAskAnswers().mockReturnValue(response.promise);
  const { queryClient, unmount } = renderInbox("/?item=ask-a");
  const moves = watchMoves();
  try {
    const card = within(await screen.findByTestId("ask-ask-a"));
    await user.click(await card.findByRole("radio", { name: "Ship" }));
    const send = card.getByRole<HTMLButtonElement>("button", { name: "Answer" });
    act(() => send.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(rowIds()).toEqual([first.id, next.id]);
    expect(heldNotDisabled(send, "Answering…")).toBe(true);
    expect(send).toHaveFocus();

    served = [{ ...next, question: "Which format after the commit?" }];
    await act(async () => queryClient.refetchQueries({ queryKey: ["inbox"] }));
    await within(shortRow(next.id)).findByText("Which format after the commit?");
    expect(rowIds()).toEqual([next.id]);
    expect(address()).toBe("/?item=ask-a");
    expect(card.getByRole("button", { name: "Answering…" })).toBe(send);
    expect(heldNotDisabled(send, "Answering…")).toBe(true);
    expect(send).toHaveFocus();
    expect(
      moves.focused.filter(({ target }) => target === screen.getByTestId("inbox-pane-scroller"))
    ).toEqual([]);

    await act(async () => {
      response.resolve({
        ...first,
        answer: { at: "2026-09-11T03:00:00Z", selected: ["Ship"], text: "", user: "alice" },
        state: "answered",
      });
      await response.promise;
    });
    await screen.findByTestId("ask-ask-b");
    const scroller = screen.getByTestId("inbox-pane-scroller");
    await waitFor(() => expect(scroller).toHaveFocus());
    expect(address()).toBe("/?item=ask-b");
    expect(rowIds()).toEqual([next.id]);
    expect(moves.focused.filter(({ target }) => target === scroller)).toEqual([
      { options: { preventScroll: true }, target: scroller },
    ]);
    expect(moves.scrolled).not.toContain(scroller);
  } finally {
    unmount();
    moves.restore();
    answerAsk.mockRestore();
    getIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    width.restore();
  }
});

test.each([
  { movesFocus: false, name: "focuses the next pane scroller without scrolling it" },
  { movesFocus: true, name: "leaves focus on the control the reader moved to" },
])("in the reading column an own Send $name", async ({ movesFocus }) => {
  const width = movableReadingPaneWidth(1440);
  const user = userEvent.setup();
  const first = inboxIssue("ask-a", "CORE-1", "Which approach?", {
    options: [{ label: "Ship" }, { label: "Hold" }],
  });
  const next = inboxIssue("ask-b", "CORE-2", "Which format?");
  const read = Promise.withResolvers<InboxRow[]>();
  const getInbox = spyOn(api, "getInbox")
    .mockResolvedValueOnce([first, next])
    .mockReturnValue(read.promise);
  const getAsk = mockAskReads([first, next]);
  const getIssue = mockIssueReads();
  const answerAsk = answerAskAnswers().mockResolvedValue({
    ...first,
    answer: { at: "2026-09-11T03:00:00Z", selected: ["Ship"], text: "", user: "alice" },
    state: "answered",
  });
  const { unmount } = renderInbox("/?item=ask-a");
  const moves = watchMoves();
  try {
    const card = within(await screen.findByTestId("ask-ask-a"));
    await user.click(await card.findByRole("radio", { name: "Ship" }));
    const send = card.getByRole("button", { name: "Answer" });
    act(() => send.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(getInbox).toHaveBeenCalledTimes(2));
    expect(address()).toBe("/?item=ask-a");
    expect(send).toHaveFocus();

    const elsewhere = screen.getByRole("button", { name: "History back" });
    if (movesFocus) act(() => elsewhere.focus());
    await act(async () => read.resolve([next]));
    await screen.findByTestId("ask-ask-b");
    const scroller = screen.getByTestId("inbox-pane-scroller");
    await waitFor(() => expect(movesFocus ? elsewhere : scroller).toHaveFocus());
    expect(address()).toBe("/?item=ask-b");
    expect(moves.focused.filter(({ target }) => target === scroller)).toEqual(
      movesFocus ? [] : [{ options: { preventScroll: true }, target: scroller }]
    );
    expect(moves.scrolled).not.toContain(scroller);
  } finally {
    unmount();
    moves.restore();
    answerAsk.mockRestore();
    getIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    width.restore();
  }
});

test("an own Answer's row the list held past a live read stays listed when the reader picks it again, until its write lands", async () => {
  const own = heldOwnSend("Answer");
  const { next, sent, user } = own;
  let served = own.asks;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const listMyReplies = spyOn(api, "listMyReplies").mockResolvedValue(threadsAnswer(own.threads));
  const queryClient = own.render();
  try {
    const listed = await own.pickAndSend();

    await user.click(shortRow("ask-b"));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    served = [{ ...next, question: "Which format after the commit?" }];
    await act(async () => {
      await queryClient.invalidateQueries();
    });
    await within(shortRow("ask-b")).findByText("Which format after the commit?");
    expect(rowIds()).toEqual(listed);

    await user.click(shortRow(sent));
    await afterFrameAndTasks();
    expect(rowIds()).toEqual(listed);
    expect(selectedIds()).toEqual([sent]);
    expect(shortRow(sent)).toHaveFocus();

    await act(own.land);
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    await afterFrameAndTasks();
    expect(rowIds()).toEqual(["ask-b"]);
    expect(within(screen.getByTestId("inbox-pane")).getByTestId("ask-ask-b")).toBeTruthy();
    expect(screen.getByTestId("inbox-pane-scroller")).toHaveFocus();
  } finally {
    own.restore();
    listMyReplies.mockRestore();
    getInbox.mockRestore();
  }
});

test.each(["column", "view"] as const)(
  "an own Reply on an ask's thread from the reading %s keeps its row, drawn read, with the selection on it",
  async (layout) => {
    const own = heldOwnSend("Reply", layout);
    const { sent } = own;
    const getInbox = spyOn(api, "getInbox").mockResolvedValue(own.asks);
    const listMyReplies = spyOn(api, "listMyReplies").mockResolvedValue(threadsAnswer(own.threads));
    const queryClient = own.render();
    try {
      const listed = await own.pickAndSend();
      await act(async () => {
        await queryClient.invalidateQueries();
      });
      await waitFor(() => expect(queryClient.isFetching()).toBe(0));
      await afterFrameAndTasks();
      expect(rowIds()).toEqual(listed);
      expect(selectedIds()).toEqual([sent]);

      listMyReplies.mockResolvedValue(
        threadsAnswer(own.threads.map((thread) => ({ ...thread, unread: false, unread_count: 0 })))
      );
      const reads = listMyReplies.mock.calls.length;
      await act(own.land);
      await waitFor(() => expect(listMyReplies.mock.calls.length).toBeGreaterThan(reads));
      await waitFor(() => expect(queryClient.isFetching()).toBe(0));
      await afterFrameAndTasks();
      expect(rowIds()).toEqual(listed);
      expect(selectedIds()).toEqual([sent]);
      expect(shortRow(sent).querySelector('[aria-label="Unread"]')).toBeNull();
      expect(screen.queryByText("This item left your Inbox.")).not.toBeInTheDocument();
      if (layout === "view") {
        expect(screen.getByTestId("inbox-reading-view")).toHaveAttribute(
          "data-inbox-reading-row",
          sent
        );
      } else {
        expect(screen.getByTestId("inbox-pane")).toBeInTheDocument();
      }
    } finally {
      own.restore();
      listMyReplies.mockRestore();
      getInbox.mockRestore();
    }
  }
);

test.each(["column", "view"] as const)(
  "an own Reply on an ask's thread from the reading %s, whose form another session's reopening of the ask takes away with the thread still listed, leaves the focus on the body and scrolls nothing",
  async (layout) => {
    const own = heldOwnSend("Reply", layout);
    const getInbox = spyOn(api, "getInbox").mockResolvedValue(own.asks);
    const listMyReplies = spyOn(api, "listMyReplies").mockResolvedValue(threadsAnswer(own.threads));
    const queryClient = own.render({ main: true });
    const scrolls: WatchedScroll[] = [];
    let stopWatching = () => {};
    try {
      const listed = await own.pickAndSend();
      const pane = within(screen.getByTestId("inbox-pane"));
      await waitFor(() => expect(pane.getByRole("button", { name: /^Replying/ })).toHaveFocus());
      await afterFrameAndTasks();
      stopWatching = watchScrolls((scroll) => scrolls.push(scroll));

      act(() => {
        queryClient.setQueryData(askThreadQuery("ask-done").queryKey, (read) =>
          read === undefined ? read : { ...read, ask: { ...read.ask, state: "open" } }
        );
      });
      await waitFor(() => expect(pane.queryByRole("textbox", { name: "Reply" })).toBeNull());
      expect(rowIds()).toEqual(listed);
      await afterFrameAndTasks();

      expect({ onBody: document.activeElement === document.body, scrolls }).toEqual({
        onBody: true,
        scrolls: [],
      });
    } finally {
      stopWatching();
      own.restore();
      listMyReplies.mockRestore();
      getInbox.mockRestore();
    }
  }
);

test.each(viewOwnSendOrders)(
  "an own %s from the reading view below the split width with %s listed, its reads adopted %s, places the focus and lists its row by the rules through %s",
  async (send, size, timing, _title, order, expected) => {
    await ownSendThrough("view", size, send, timing, order, expected);
  }
);

test.each(answerChangeOrders)(
  "an own %s with %s listed, its reads adopted %s, places the focus and lists its row by the rules of an Answer through %s",
  async (send, size, timing, _title, order, expected, layout) => {
    await ownSendThrough(layout, size, send, timing, order, expected);
  }
);

test.each(
  (["Answer", "Reply"] as const).flatMap((send) =>
    OWN_SEND_SIZES.map((size) => [send, size] as const)
  )
)(
  "an own %s from the reading column with %s listed, refused after a live read took its row from the reader's focus, leaves the focus on the body as its column goes",
  async (send, size) => {
    await ownSendThrough(
      "column",
      size,
      send,
      "at once",
      ["pick X", "read", "refuse"],
      [
        { atPress: false, back: "taken", listed: true },
        { atPress: false, listed: false },
        { atPress: false, listed: false },
      ]
    );
  }
);

test.each(
  (["column", "view"] as const).flatMap((layout) =>
    OWN_SEND_SIZES.flatMap((size) =>
      [
        {
          after: [
            { atPress: false, listed: false },
            { atPress: false, listed: false },
          ],
          order: ["read", "land"] as const,
        },
        {
          after: [
            { atPress: false, listed: true },
            { atPress: false, listed: false },
          ],
          order: ["land", "read"] as const,
        },
      ].map(({ after, order }) => [layout, size, order.join(", "), order, after] as const)
    )
  )
)(
  "an own Reply from the reading %s with %s listed, its thread dismissed elsewhere, leaves the focus on the body through %s",
  async (layout, size, _title, order, after) => {
    await ownSendThrough(layout, size, "Reply", "at once", order, after);
  }
);

test.each(
  (["Answer", "Change of an answer", "Reply"] as const).flatMap((send) =>
    OWN_SEND_SIZES.map((size) => [send, size] as const)
  )
)(
  "an own %s from the reading column with %s listed, its row taken by a live read with the focus kept on its Send, leaves the focus on the body as its refusal takes the column",
  async (send, size) => {
    await ownSendThrough(
      "column",
      size,
      send,
      "at once",
      ["read", "refuse"],
      [
        { atPress: false, listed: false },
        { atPress: false, listed: false },
      ]
    );
  }
);

test("an own Answer from the reading column, its row taken from the reader's focus, then j to the other row, which another session withdraws, leaves the focus on the body", async () => {
  await ownSendThrough(
    "column",
    "two rows",
    "Answer",
    "at once",
    ["pick X", "read", "answer", "j", "read-back dropping X", "Y withdrawn"],
    [
      { atPress: false, back: "taken", listed: true },
      { atPress: false, listed: false },
      { atPress: false, listed: false },
      { atPress: false, listed: false },
      { atPress: false, listed: false },
      { atPress: false, listed: false },
    ]
  );
});

test.each([
  { at: "the next row's own stop", listed: ["ask-a", "ask-b"], lands: "ask-b", sent: "ask-a" },
  {
    at: "the row before it, from the last row",
    listed: ["ask-a", "ask-b"],
    lands: "ask-a",
    sent: "ask-b",
  },
  {
    at: "the list's own stop, from the only row",
    listed: ["ask-a"],
    lands: undefined,
    sent: "ask-a",
  },
])(
  "below the split width, an own Answer's row that leaves after Back to the Inbox list hands its focus to $at",
  async ({ listed, lands, sent }) => {
    const restoreViewport = setInboxViewport({ width: PHONE_LAYOUT_WIDTH });
    const user = userEvent.setup();
    const rows = listed.map((id, at) =>
      inboxIssue(id, `CORE-${at + 1}`, `Question ${at + 1}?`, { options: [{ label: "Ship" }] })
    );
    const asked = rows.find((row) => row.id === sent);
    if (asked === undefined) throw new Error(`${sent} is not listed`);
    let served = rows;
    const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
    const getAsk = mockAskReads(rows);
    const getIssue = mockIssueReads();
    const answer = Promise.withResolvers<InboxRow>();
    const answerAsk = answerAskAnswers().mockReturnValue(answer.promise);
    const { unmount } = renderInbox();
    try {
      await waitFor(() => expect(rowIds()).toEqual([...listed]));
      await user.click(shortRow(asked.id));
      const view = within(await screen.findByTestId("inbox-reading-view"));
      await user.click(await view.findByRole("radio", { name: "Ship" }));
      await user.click(view.getByRole("button", { name: "Answer" }));
      await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
      await user.click(view.getByRole("button", { name: "Back to the Inbox list" }));
      await waitFor(() =>
        expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument()
      );
      expect(shortRow(asked.id)).toHaveFocus();

      served = rows.filter((row) => row !== asked);
      await act(async () => {
        answer.resolve({
          ...asked,
          answer: { at: "2026-09-11T03:00:00Z", selected: ["Ship"], text: "", user: "alice" },
          state: "answered",
        });
        await answer.promise;
      });
      await waitFor(() => expect(rowIds()).toEqual(listed.filter((id) => id !== asked.id)));
      await afterFrameAndTasks();
      expect(document.activeElement).toBe(
        lands === undefined ? screen.getByTestId("inbox-list") : shortRow(lands)
      );
    } finally {
      unmount();
      restoreViewport();
      answerAsk.mockRestore();
      getIssue.mockRestore();
      getAsk.mockRestore();
      getInbox.mockRestore();
    }
  }
);

const THREAD_NOT_REFRESHED = "Could not refresh this thread. Showing what was last loaded.";

function heldThreadSend() {
  const next = inboxIssue("ask-b", "CORE-2", "Which format?");
  const root: Comment = {
    ...postedComment("CORE-1", "", "The retry budget is too small."),
    ask_id: null,
    author: { id: "bob", kind: "user" },
    id: "comment-1",
    turn: null,
  };
  const thread = replyRow("comment-1", {
    issue: { key: "CORE-1", title: "Fix the thing" },
    subject: "The retry budget",
  });
  let threadRows = [thread];
  const sent = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockReturnValue(sent.promise);
  const listMyReplies = spyOn(api, "listMyReplies").mockImplementation(async () =>
    threadsAnswer(threadRows)
  );
  const mocks = [
    spyOn(api, "getInbox").mockResolvedValue([next]),
    mockAskReads([next]),
    mockIssueReads(),
    listMyReplies,
    spyOn(api, "getComment").mockResolvedValue({ comment: root, replies: [] }),
    spyOn(api, "listAgents").mockResolvedValue([]),
    createComment,
  ];
  return {
    createComment,
    land: async () => {
      threadRows = threadRows.map((row) => ({ ...row, unread: false, unread_count: 0 }));
      sent.resolve({
        ...root,
        author: { id: "alice", kind: "user" },
        body: "Agreed, raising it.",
        id: "comment-2",
        reply_to: "comment-1",
      });
      await sent.promise;
    },
    leaveThreadOut: () => {
      threadRows = [];
    },
    listMyReplies,
    restore: () => {
      for (const mock of mocks) mock.mockRestore();
    },
    sendFromColumn: async (user: UserEvent) => {
      await waitFor(() => expect(rowIds()).toEqual(["reply:comment-1", "ask-b"]));
      expect(shortRow("reply:comment-1").querySelector('[aria-label="Unread"]')).not.toBeNull();
      await user.click(shortRow("reply:comment-1"));
      await waitFor(() => expect(selectedIds()).toEqual(["reply:comment-1"]));
      const pane = within(screen.getByTestId("inbox-pane"));
      await user.click(await pane.findByRole("textbox", { name: "Reply" }));
      await user.paste("Agreed, raising it.");
      await user.click(pane.getByRole("button", { name: "Send" }));
      await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    },
  };
}

test("a thread's own Send from the reading column, its row taken from the reader's focus by a live read while the write is out, leaves the focus on the body", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const own = heldThreadSend();
  const scrolls: WatchedScroll[] = [];
  const { queryClient, unmount } = renderInbox();
  let stopWatching = () => {};
  try {
    await own.sendFromColumn(user);

    await user.click(shortRow("ask-b"));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    await user.click(shortRow("reply:comment-1"));
    await afterFrameAndTasks();
    expect(selectedIds()).toEqual(["reply:comment-1"]);
    expect(shortRow("reply:comment-1")).toHaveFocus();
    stopWatching = watchScrolls((scroll) => scrolls.push(scroll));

    own.leaveThreadOut();
    await act(async () => {
      await queryClient.invalidateQueries();
    });
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    await afterFrameAndTasks();
    expect(rowIds()).toEqual(["ask-b"]);
    expect(document.activeElement).toBe(document.body);

    await act(own.land);
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    await afterFrameAndTasks();
    expect(rowIds()).toEqual(["ask-b"]);
    expect(document.activeElement).toBe(document.body);
    expect(scrolls).toEqual([]);
  } finally {
    unmount();
    stopWatching();
    narrow();
    own.restore();
  }
});

test.each([false, true])(
  "a thread's own Send from the reading column, its thread dismissed elsewhere while the write is out, leaves focus on the body as the column moves on (scrolled away: %j)",
  async (scrolledAway) => {
    const user = userEvent.setup();
    const narrow = widenToReadingPane();
    const own = heldThreadSend();
    const scrolls: WatchedScroll[] = [];
    const stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
    const { queryClient, unmount } = renderInbox();
    const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
    let restoreSendBox = () => {};
    try {
      await own.sendFromColumn(user);
      const send = within(screen.getByTestId("inbox-pane")).getByRole("button", {
        name: /^(Send|Sending…)$/,
      });
      expect(send).toHaveFocus();
      if (scrolledAway) {
        const sendBox = spyOn(send, "getBoundingClientRect").mockReturnValue(
          new DOMRect(0, -900, 100, 40)
        );
        restoreSendBox = () => sendBox.mockRestore();
        Object.defineProperty(window, "scrollY", {
          configurable: true,
          value: 900,
          writable: true,
        });
        act(() => void document.dispatchEvent(new Event("scroll")));
        await afterFrameAndTasks();
        expect(send).toHaveFocus();
      }

      own.leaveThreadOut();
      await act(async () => {
        await queryClient.invalidateQueries();
      });
      await waitFor(() => expect(queryClient.isFetching()).toBe(0));
      await afterFrameAndTasks();
      expect(rowIds()).toEqual(["ask-b"]);
      expect(send).toHaveFocus();

      await act(own.land);
      await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
      await waitFor(() => expect(queryClient.isFetching()).toBe(0));
      await afterFrameAndTasks();
      expect(send.isConnected).toBe(false);
      expect(document.activeElement).toBe(document.body);
      expect(scrolls).toEqual([]);
    } finally {
      unmount();
      stopWatching();
      restoreSendBox();
      if (scrollY === undefined) Reflect.deleteProperty(window, "scrollY");
      else Object.defineProperty(window, "scrollY", scrollY);
      narrow();
      own.restore();
    }
  }
);

test("a thread's own Send from the reading column keeps the focus, and the thread, when the thread's read after it gets no answer, and when a later one does", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const own = heldThreadSend();
  const reread = Promise.withResolvers<never>();
  const stopFixup = emulateChromiumFocusFixup();
  const { queryClient, unmount } = renderInbox("/", {
    client: new DispatchQueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    }),
    main: true,
  });
  try {
    await own.sendFromColumn(user);
    const send = within(screen.getByTestId("inbox-pane")).getByRole("button", {
      name: /^(Send|Sending…)$/,
    });
    const getComment = spyOn(api, "getComment");
    const answered = await api.getComment("comment-1");
    const reads = own.listMyReplies.mock.calls.length;
    getComment.mockReturnValue(reread.promise);
    await act(own.land);
    await waitFor(() => expect(own.listMyReplies.mock.calls.length).toBeGreaterThan(reads));
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(send).toHaveFocus();

    await act(async () => reread.reject(noAnswer()));
    await screen.findByText("Could not refresh this thread. Showing what was last loaded.");
    await afterFrameAndTasks();
    expectKept("this thread", send, "Send");
    const pane = screen.getByRole("region", { name: "Question body" });
    await waitFor(() => expect(pane).toHaveTextContent(THREAD_NOT_REFRESHED));
    await afterFrameAndTasks();
    expect(pane).not.toHaveTextContent("Could not load this thread.");
    expect(pane).toHaveTextContent("The retry budget is too small.");

    getComment.mockResolvedValue({
      ...answered,
      replies: [
        {
          ...answered.comment,
          author: { id: "alice", kind: "user" },
          body: "Agreed, raising it.",
          id: "comment-2",
          reply_to: "comment-1",
        },
      ],
    });
    await act(async () => queryClient.invalidateQueries({ queryKey: ["comment", "comment-1"] }));
    await waitFor(() => expect(screen.queryByText(/^Could not refresh this thread/)).toBeNull());
    const foot = () => screen.getByTestId("inbox-pane").querySelector("[data-held-foot]");
    await waitFor(() => expect(foot()).toHaveTextContent("Agreed, raising it."));
    expect(pane).not.toHaveTextContent(THREAD_NOT_REFRESHED);
    await afterFrameAndTasks();
    expect(send).toHaveFocus();
  } finally {
    reread.reject(new Error("closed"));
    unmount();
    narrow();
    stopFixup();
    own.restore();
  }
});

test("a thread's own Send from the reading column whose read-back the list takes in after a press between the rows keeps its row and the column on it, with the focus where the press put it", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const own = heldThreadSend();
  const { queryClient, unmount } = renderInbox("/", { main: true });
  const moves = watchMoves();
  try {
    await own.sendFromColumn(user);
    expect(screen.getByTestId("inbox-pane").contains(document.activeElement)).toBe(true);

    const letGo = await pressOverList(queryClient);
    const main = screen.getByRole("main");
    expect(document.activeElement).toBe(main);
    const pressed = {
      focused: moves.focused.length,
      scrolled: moves.scrolled.length,
      scrollY: window.scrollY,
    };
    const reads = own.listMyReplies.mock.calls.length;
    await act(own.land);
    await waitFor(() => expect(own.listMyReplies.mock.calls.length).toBeGreaterThan(reads));
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    await afterFrameAndTasks();
    expect(rowIds()).toEqual(["reply:comment-1", "ask-b"]);
    expect(selectedIds()).toEqual(["reply:comment-1"]);
    expect(document.activeElement).toBe(main);

    await letGo();
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    await afterFrameAndTasks();
    expect(rowIds()).toEqual(["reply:comment-1", "ask-b"]);
    expect(selectedIds()).toEqual(["reply:comment-1"]);
    expect(shortRow("reply:comment-1").querySelector('[aria-label="Unread"]')).toBeNull();
    expect(screen.getByTestId("inbox-pane")).toBeInTheDocument();
    expect({
      focused: moves.focused.length - pressed.focused,
      onMain: document.activeElement === main,
      scrolled: moves.scrolled.length - pressed.scrolled,
      scrollY: window.scrollY,
    }).toEqual({ focused: 0, onMain: true, scrolled: 0, scrollY: pressed.scrollY });
  } finally {
    unmount();
    moves.restore();
    narrow();
    own.restore();
  }
});

test.each([...OWN_SEND_TIMINGS])(
  "a thread card's own Send in the drawer, its read-back adopted %s, keeps its row and the focus on its box's Send",
  async (timing) => {
    const user = userEvent.setup();
    const own = heldThreadSend();
    const { queryClient, unmount } = renderInbox("/?group=none", { pane: false });
    try {
      await waitFor(() => expect(rowIds()).toEqual(["reply:comment-1", "ask-b"]));
      const row = shortRow("reply:comment-1");
      expect(row.querySelector('[aria-label="Unread"]')).not.toBeNull();
      await user.click(await within(row).findByRole("textbox", { name: "Reply" }));
      await user.paste("Agreed, raising it.");
      const send = within(row).getByRole("button", { name: "Send" });
      act(() => send.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(own.createComment).toHaveBeenCalledTimes(1));

      const letGo = await holdListReads(timing, queryClient);
      const reads = own.listMyReplies.mock.calls.length;
      await act(own.land);
      await waitFor(() => expect(own.listMyReplies.mock.calls.length).toBeGreaterThan(reads));
      await waitFor(() => expect(queryClient.isFetching()).toBe(0));
      await afterFrameAndTasks();
      if (letGo !== null) {
        expect(rowIds()).toEqual(["reply:comment-1", "ask-b"]);
        expect(within(row).getByRole("button", { name: "Send" })).toHaveFocus();
        await letGo();
        await waitFor(() => expect(queryClient.isFetching()).toBe(0));
        await afterFrameAndTasks();
      }
      expect(rowIds()).toEqual(["reply:comment-1", "ask-b"]);
      expect(shortRow("reply:comment-1")).toBe(row);
      expect(within(row).getByRole("button", { name: "Send" })).toHaveFocus();
      expect(row.querySelector('[aria-label="Unread"]')).toBeNull();
      expect(focusLost()).toBe(false);
    } finally {
      unmount();
      own.restore();
    }
  }
);

type LivePressKind =
  | "an Unfollow out in the ask card"
  | "an Unsubscribe out in the ask card"
  | "an Un-snooze out in the head"
  | "a refused Assign to me"
  | "a refused Snooze"
  | "a Snooze refused in one commit with the live read"
  | "a refused hand-on"
  | "a click on no control while a Reply is out"
  | "a composer Reply waiting on an agent's state"
  | "a composer Reply out";

interface LivePress {
  readonly asks: readonly InboxRow[];
  readonly threads: readonly MyReplyRow[];
  readonly route: string;
  readonly x: string;
  readonly reach?: (user: UserEvent) => Promise<void>;
  readonly press: (user: UserEvent, pane: HTMLElement, layout: "column" | "view") => Promise<void>;
  readonly pressedIn?: () => Element;
  readonly refuse?: () => Promise<void>;
  readonly refuseWithRead?: () => Promise<void>;
  readonly answer?: () => Promise<void>;
  readonly beforeAnswer?: (pane: HTMLElement) => void;
  readonly restore: () => void;
}

function composerThread(ys: readonly InboxRow[], draft: string) {
  const root: Comment = {
    ...postedComment("CORE-1", "", "The retry budget is too small."),
    ask_id: null,
    author: { id: "bob", kind: "user" },
    id: "comment-1",
    turn: null,
  };
  const sent = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockReturnValue(sent.promise);
  const mocks = [
    mockAskReads(ys),
    spyOn(api, "getComment").mockResolvedValue({ comment: root, replies: [] }),
    createComment,
  ];
  return {
    asks: ys,
    createComment,
    land: async () => {
      sent.resolve({
        ...root,
        author: { id: "alice", kind: "user" },
        body: draft,
        id: "comment-2",
        reply_to: "comment-1",
      });
      await sent.promise;
    },
    press: async (user: UserEvent, pane: HTMLElement) => {
      await user.click(await within(pane).findByRole("textbox", { name: "Reply" }));
      await user.paste(draft);
      await user.click(within(pane).getByRole("button", { name: "Send" }));
    },
    restore: () => {
      for (const mock of mocks) mock.mockRestore();
    },
    route: "/",
    threads: [
      replyRow("comment-1", {
        issue: { key: "CORE-1", title: "Fix the thing" },
        subject: "The retry budget",
      }),
    ],
    x: "reply:comment-1",
  };
}

function answeredAskThread(by: string) {
  const ask = issueAsk({
    answer: { at: "2026-09-11T03:00:00Z", selected: ["Ship"], text: "", user: by },
    id: "ask-done",
    issue: { assignee: "bob", key: "CORE-3", title: "Bob's issue" },
    issue_key: "CORE-3",
    options: [{ label: "Ship" }, { label: "Hold" }],
    question: "Which approach?",
    state: "answered",
  });
  const thread = replyRow("ask-done", {
    issue: { key: "CORE-3", title: "Bob's issue" },
    kind: "ask",
    ref: "/issues/CORE-3/asks/ask-done",
    subject: "Which approach?",
  });
  return { ask, thread };
}

function askX(overrides: Partial<InboxRow> = {}, projectDefault?: string | null): InboxRow {
  return issueAsk({ id: "ask-a", question: "Which approach?", ...overrides }, projectDefault);
}

const X_FOLLOWER = { session_id: "0123456789abcdef", since: "2026-09-14T10:00:00Z" };

function followedAskReads(rows: readonly InboxRow[]) {
  return spyOn(api, "getAsk").mockImplementation(async (id: string) => {
    const ask = rows.find((row) => row.id === id);
    if (ask === undefined) throw new Error(`no fixture for ${id}`);
    return {
      answers: [],
      ask,
      claimant: null,
      edits: [],
      followers: id === "ask-a" ? [X_FOLLOWER] : [],
      replies: [],
      route: null,
      route_holder: null,
      route_status: null,
      route_status_reason: null,
    };
  });
}

async function removeRecipient(
  user: UserEvent,
  pane: HTMLElement,
  list: string,
  remove: "Unfollow" | "Unsubscribe"
): Promise<void> {
  const reaches = pane.querySelector<HTMLElement>("[data-ask-reaches]");
  if (reaches === null) throw new Error("X's card draws no recipients control");
  await user.click(reaches);
  const recipients = within(pane).getByRole("region", { name: "Recipients" });
  const listed = await within(recipients).findByRole("list", { name: list });
  await user.click(within(listed).getByRole("button", { name: remove }));
  await user.click(
    within(screen.getByRole("dialog", { name: remove })).getByRole("button", { name: "Confirm" })
  );
}

const LIVE_PRESSES: Record<LivePressKind, (ys: readonly InboxRow[]) => LivePress> = {
  "an Unfollow out in the ask card": (ys) => {
    const x = askX({
      thread: {
        answers: [],
        claimant: null,
        edits: [],
        followers: [X_FOLLOWER],
        replies: [],
        route: null,
        route_holder: null,
        route_status: null,
        route_status_reason: null,
      },
    });
    const removed = Promise.withResolvers<void>();
    const removeAskFollower = spyOn(api, "removeAskFollower").mockReturnValue(removed.promise);
    const getAsk = followedAskReads([x, ...ys]);
    return {
      answer: async () => {
        removed.resolve();
        await removed.promise;
      },
      asks: [x, ...ys],
      press: async (user, pane) => {
        await removeRecipient(user, pane, "Followers", "Unfollow");
        await waitFor(() => expect(removeAskFollower).toHaveBeenCalledTimes(1));
      },
      pressedIn: () => screen.getByRole("region", { name: "Recipients" }),
      restore: () => {
        getAsk.mockRestore();
        removeAskFollower.mockRestore();
      },
      route: "/",
      threads: [],
      x: "ask-a",
    };
  },
  "an Unsubscribe out in the ask card": (ys) => {
    const x = askX();
    mocks.getIssueSubscribers.mockResolvedValue({
      rows: [
        {
          last_seen: Date.now(),
          live: true,
          removable: true,
          session_id: "b0b0b0b0b0b0b0b0",
          title: "Platform PO",
          topics: ["notifications.dispatch.issue.CORE-1.>"],
        },
      ],
    });
    const removed = Promise.withResolvers<void>();
    const unsubscribe = spyOn(api, "unsubscribeIssueSession").mockReturnValue(removed.promise);
    const getAsk = mockAskReads([x, ...ys]);
    return {
      answer: async () => {
        removed.resolve();
        await removed.promise;
      },
      asks: [x, ...ys],
      press: async (user, pane) => {
        await removeRecipient(user, pane, "Via issue subscription", "Unsubscribe");
        await waitFor(() => expect(unsubscribe).toHaveBeenCalledTimes(1));
      },
      pressedIn: () => screen.getByRole("region", { name: "Recipients" }),
      restore: () => {
        getAsk.mockRestore();
        unsubscribe.mockRestore();
      },
      route: "/",
      threads: [],
      x: "ask-a",
    };
  },
  "an Un-snooze out in the head": (ys) => {
    const x = askX({ snoozed_until: soon() });
    const unsnoozed = Promise.withResolvers<void>();
    const unsnoozeAsk = answerAskUnsnoozes().mockReturnValue(unsnoozed.promise);
    const getAsk = mockAskReads([x, ...ys]);
    return {
      answer: async () => {
        unsnoozed.resolve();
        await unsnoozed.promise;
      },
      asks: [x, ...ys],
      press: async (user, pane) => {
        await user.click(
          within(pane).getByRole("button", { name: "Un-snooze CORE-1: Which approach?" })
        );
        await waitFor(() => expect(unsnoozeAsk).toHaveBeenCalledTimes(1));
      },
      reach: async (user) => {
        await user.click(await screen.findByRole("button", { name: /^Snoozed \(1\)/ }));
      },
      restore: () => {
        getAsk.mockRestore();
        unsnoozeAsk.mockRestore();
      },
      route: "/",
      threads: [],
      x: "ask-a",
    };
  },
  "a refused Assign to me": (ys) => {
    const x = askX({ issue: { assignee: null, key: "CORE-1", title: "Nobody's issue" } }, null);
    const save = Promise.withResolvers<Issue>();
    const patchIssue = answerIssuePatches().mockReturnValue(save.promise);
    const getAsk = mockAskReads([x, ...ys]);
    return {
      asks: [x, ...ys],
      press: async (user, pane) => {
        await user.click(
          within(pane).getByRole("button", {
            name: "Assign CORE-1 to me",
          })
        );
        await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
      },
      refuse: async () => {
        save.reject(
          new ApiError(409, { code: "ISSUE_CLOSED", error: "CORE-1 is closed; reopen it first" })
        );
        await save.promise.catch(() => undefined);
      },
      restore: () => {
        getAsk.mockRestore();
        patchIssue.mockRestore();
      },
      route: "/?assignee=everyone",
      threads: [],
      x: "ask-a",
    };
  },
  "a refused Snooze": (ys) => {
    const x = askX();
    const snoozed = Promise.withResolvers<AskSnoozeMark>();
    const snoozeAsk = answerAskSnoozes().mockReturnValue(snoozed.promise);
    const getAsk = mockAskReads([x, ...ys]);
    return {
      asks: [x, ...ys],
      press: async (user, pane) => {
        await pickIn(
          user,
          () => within(pane).getByLabelText("Snooze CORE-1: Which approach?"),
          "Tomorrow"
        );
        await waitFor(() => expect(snoozeAsk).toHaveBeenCalledTimes(1));
      },
      refuse: async () => {
        snoozed.reject(new ApiError(400, { error: "Dispatch refused this snooze." }));
        await snoozed.promise.catch(() => undefined);
      },
      restore: () => {
        getAsk.mockRestore();
        snoozeAsk.mockRestore();
      },
      route: "/",
      threads: [],
      x: "ask-a",
    };
  },
  "a Snooze refused in one commit with the live read": (ys) => {
    const { refuse, ...snooze } = LIVE_PRESSES["a refused Snooze"](ys);
    return { ...snooze, refuseWithRead: refuse };
  },
  "a refused hand-on": (ys) => {
    const x = askX({
      asked_of: "alice",
      issue: { assignee: "bob", key: "CORE-1", title: "Bob's issue" },
    });
    const handOn = Promise.withResolvers<InboxRow>();
    const handAskTo = answerAskHandOns().mockReturnValue(handOn.promise);
    const people = mockPeople();
    const getAsk = mockAskReads([x, ...ys]);
    return {
      asks: [x, ...ys],
      press: async (user, pane) => {
        await handOnFromMenu(user, pane, "bob");
        await waitFor(() => expect(handAskTo).toHaveBeenCalledTimes(1));
      },
      refuse: async () => {
        handOn.reject(
          new ApiError(409, {
            code: "ASK_NOT_OPEN",
            error: "only open asks may be handed to another person",
          })
        );
        await handOn.promise.catch(() => undefined);
      },
      restore: () => {
        getAsk.mockRestore();
        people.mockRestore();
        handAskTo.mockRestore();
      },
      route: "/",
      threads: [],
      x: "ask-a",
    };
  },
  "a click on no control while a Reply is out": (ys) => {
    const { ask, thread } = answeredAskThread("bob");
    const reply = Promise.withResolvers<Comment>();
    const createComment = answerIssueComments().mockReturnValue(reply.promise);
    const getAsk = mockAskReads([ask, ...ys]);
    return {
      answer: async () => {
        reply.resolve(postedComment("CORE-3", "ask-done", "Thanks, shipping it."));
        await reply.promise;
      },
      asks: ys,
      beforeAnswer: (pane) => {
        const words = within(pane).getAllByText("Which approach?").at(-1);
        if (words === undefined) throw new Error("X's column draws no question");
        words.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
        words.closest<HTMLElement>(PRESS_FOCUSABLE)?.focus();
        words.dispatchEvent(new PointerEvent("pointerup", { bubbles: true }));
        words.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      },
      press: async (user, pane) => {
        await user.click(await within(pane).findByRole("textbox", { name: "Reply" }));
        await user.paste("Thanks, shipping it.");
        await user.click(within(pane).getByRole("button", { name: "Reply" }));
        await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
      },
      restore: () => {
        getAsk.mockRestore();
        createComment.mockRestore();
      },
      route: "/",
      threads: [thread],
      x: "reply:ask-done",
    };
  },
  "a composer Reply waiting on an agent's state": (ys) => {
    const states = spyOn(api, "listAgentStates").mockReturnValue(new Promise(() => {}));
    const agents = spyOn(api, "listAgents").mockReturnValue(new Promise(() => {}));
    const thread = composerThread(
      ys,
      "dispatch://agent/01a0e0c1-0000-7000-8000-00000000f00d Then I take it from six."
    );
    return {
      ...thread,
      press: async (user, pane) => {
        await thread.press(user, pane);
        await waitFor(() =>
          expect(states.mock.calls.flatMap(([sessions]) => sessions)).toContain(
            "01a0e0c1-0000-7000-8000-00000000f00d"
          )
        );
        expect(thread.createComment).not.toHaveBeenCalled();
      },
      restore: () => {
        thread.restore();
        agents.mockRestore();
        states.mockRestore();
      },
    };
  },
  "a composer Reply out": (ys) => {
    const agents = spyOn(api, "listAgents").mockResolvedValue([]);
    const thread = composerThread(ys, "Agreed, raising it.");
    return {
      ...thread,
      answer: thread.land,
      press: async (user, pane) => {
        await thread.press(user, pane);
        await waitFor(() => expect(thread.createComment).toHaveBeenCalledTimes(1));
      },
      restore: () => {
        thread.restore();
        agents.mockRestore();
      },
    };
  },
};

async function livePressThenTakenElsewhere(
  kind: LivePressKind,
  layout: "column" | "view",
  size: OwnSendSize,
  steppedAway = false
): Promise<void> {
  const user = userEvent.setup();
  const narrow =
    layout === "column" ? widenToReadingPane() : setInboxViewport({ width: PHONE_LAYOUT_WIDTH });
  const ys = size === "two rows" ? [inboxIssue("ask-b", "CORE-2", "Which format?")] : [];
  const live = LIVE_PRESSES[kind](ys);
  let asks = live.asks;
  let threads = live.threads;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => [...asks]);
  const listMyReplies = spyOn(api, "listMyReplies").mockImplementation(async () =>
    threadsAnswer(threads)
  );
  const getIssue = mockIssueReads();
  const { queryClient, unmount } = renderInbox(live.route, { main: true });
  const scrolls: WatchedScroll[] = [];
  let stopWatching = () => {};
  let clockHeld = false;
  const readsSettled = () =>
    expect(
      queryClient.isFetching({ queryKey: ["inbox"] }) +
        queryClient.isFetching({ queryKey: inboxThreadsQuery().queryKey })
    ).toBe(0);
  const xDrawn = () =>
    rowIds().includes(live.x) ||
    (screen.queryByTestId("inbox-pane") !== null &&
      new URLSearchParams(address().split("?")[1]).get("item") === live.x);
  try {
    await live.reach?.(user);
    await waitFor(() => {
      expect(rowIds()).toContain(live.x);
      if (size === "two rows") expect(rowIds()).toContain("ask-b");
    });
    await user.click(shortRow(live.x));
    await waitFor(() => expect(selectedIds()).toEqual([live.x]));
    if (steppedAway) {
      const ids = rowIds();
      await user.keyboard(ids.indexOf(live.x) < ids.indexOf("ask-b") ? "j" : "k");
      await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
      await user.click(shortRow(live.x));
      await waitFor(() => expect(selectedIds()).toEqual([live.x]));
    }
    const pane = await screen.findByTestId("inbox-pane");
    const waitsForSnoozeHold = kind === "an Un-snooze out in the head";
    if (waitsForSnoozeHold) {
      jest.useFakeTimers();
      clockHeld = true;
      await live.press(userOnFakeClock(), pane, layout);
      await tick(50, 10);
    } else {
      await live.press(user, pane, layout);
      await afterFrameAndTasks();
    }

    stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
    asks = ys;
    threads = [];
    const focused = document.activeElement;
    const inboxReads = getInbox.mock.calls.length;
    const reads = inboxReads + listMyReplies.mock.calls.length;
    let letFramesGo: (() => Promise<void>) | undefined;
    try {
      if (live.refuse !== undefined) {
        letFramesGo = holdFrames();
        await act(live.refuse);
      }
      await act(async () => {
        await live.refuseWithRead?.();
        expect(pressMadeIn(live.pressedIn?.() ?? pane)).toBe(true);
        const beforeHeldRead = getInbox.mock.calls.length;
        const read = queryClient.invalidateQueries({ queryKey: ["inbox"] });
        if (waitsForSnoozeHold) {
          await jump(0);
          expect(getInbox.mock.calls.length, "the Inbox read is still held").toBe(beforeHeldRead);
          await jump(SEND_DEADLINE_MS);
          expect(
            getInbox.mock.calls.length,
            "the held Inbox read starts when the send deadline passes"
          ).toBeGreaterThan(beforeHeldRead);
        }
        await read;
        if (waitsForSnoozeHold) {
          const inbox = queryClient.getQueryData<InboxRow[]>(inboxQuery().queryKey);
          expect(inbox?.map(({ id }) => id)).toEqual(ys.map(({ id }) => id));
          try {
            realClock();
          } finally {
            jest.useRealTimers();
            clockHeld = false;
          }
        }
        await queryClient.invalidateQueries({ queryKey: inboxThreadsQuery().queryKey });
      });
    } finally {
      await letFramesGo?.();
    }
    await waitFor(() =>
      expect(getInbox.mock.calls.length + listMyReplies.mock.calls.length).toBeGreaterThan(reads)
    );
    await waitFor(readsSettled);
    await afterFrameAndTasks();
    if (document.activeElement !== focused) expect(document.activeElement).toBe(document.body);

    const { answer, beforeAnswer } = live;
    if (answer !== undefined) {
      const held = xDrawn();
      if (beforeAnswer !== undefined) expect(held).toBe(true);
      await act(async () => {
        if (held) {
          beforeAnswer?.(pane);
          expect(pressMadeIn(pane)).toBe(true);
        }
        await answer();
      });
      await waitFor(() => expect(xDrawn()).toBe(false));
      await waitFor(readsSettled);
      await afterFrameAndTasks();
    }
    expect({
      drawn: xDrawn(),
      onBody: document.activeElement === document.body,
      rows: rowIds(),
      scrolls,
    }).toEqual({ drawn: false, onBody: true, rows: ys.map((row) => row.id), scrolls: [] });
  } finally {
    if (clockHeld) jest.useRealTimers();
    unmount();
    stopWatching();
    narrow();
    live.restore();
    getIssue.mockRestore();
    listMyReplies.mockRestore();
    getInbox.mockRestore();
  }
}

test.each(
  (Object.keys(LIVE_PRESSES) as LivePressKind[]).flatMap((kind) =>
    (["column", "view"] as const).flatMap((layout) =>
      OWN_SEND_SIZES.map(
        (size) =>
          [
            kind,
            layout === "column" ? "reading column" : "reading view below the split width",
            size,
            layout,
          ] as const
      )
    )
  )
)(
  "%s in the %s with %s listed, its row taken by another tab's live read, leaves the focus on the body and scrolls nothing",
  async (kind, _where, size, layout) => {
    await livePressThenTakenElsewhere(kind, layout, size);
  }
);

test.each(Object.keys(LIVE_PRESSES) as LivePressKind[])(
  "%s in the reading column beside a row the reader stepped to and came back from by a pick, its row taken by another tab's live read, leaves the focus on the body and scrolls nothing",
  async (kind) => {
    await livePressThenTakenElsewhere(kind, "column", "two rows", true);
  }
);

interface ThreadTake {
  readonly after: readonly InboxRow[];
  readonly ask: InboxRow;
  readonly land: () => Promise<void>;
  readonly press: (user: UserEvent, pane: HTMLElement) => Promise<void>;
  readonly restore: () => void;
}

type ThreadTakeKind =
  | "Decline"
  | "Assign to me"
  | "Assign to me in the head's menu"
  | "Hand-on to the reader";

function assignTake(press: (user: UserEvent, pane: HTMLElement) => Promise<void>): ThreadTake {
  const ask = askX({ issue: { assignee: null, key: "CORE-1", title: "An issue" } }, null);
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockReturnValue(save.promise);
  return {
    after: [
      {
        ...ask,
        issue: { assignee: "alice", key: "CORE-1", title: "An issue" },
        waiting_on_person: "alice",
      },
    ],
    ask,
    land: async () => {
      save.resolve(narrowIssueOf(ask, "alice"));
      await save.promise;
    },
    press: async (user, pane) => {
      await press(user, pane);
      await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    },
    restore: () => patchIssue.mockRestore(),
  };
}

const THREAD_TAKES: Record<ThreadTakeKind, () => ThreadTake> = {
  "Assign to me": () =>
    assignTake(async (user, pane) => {
      await user.click(await within(pane).findByRole("button", { name: "Assign CORE-1 to me" }));
    }),
  "Assign to me in the head's menu": () =>
    assignTake(async (user, pane) => {
      const more = await within(pane).findByRole("button", { name: "More" });
      const inHead = pane.querySelector<HTMLElement>("[data-head-assign]");
      if (inHead === null) throw new Error("the head drew no place for Assign to me");
      spyOn(inHead, "getClientRects").mockReturnValue([] as unknown as DOMRectList);
      await user.click(more);
      await user.click(await screen.findByRole("menuitem", { name: "Assign CORE-1 to me" }));
    }),
  Decline: () => {
    const ask = askX();
    const sent = Promise.withResolvers<Ask>();
    const declineAsk = answerAskDeclines().mockReturnValue(sent.promise);
    return {
      after: [],
      ask,
      land: async () => {
        sent.resolve({
          ...ask,
          resolution: {
            actor: { id: "alice", kind: "user" },
            at: "2026-09-11T03:00:00Z",
            dispatch_words: "The person chose not to answer this question.",
            kind: "declined",
            reason: "",
          },
          state: "resolved",
        });
        await sent.promise;
      },
      press: async (user, pane) => {
        await user.click(await within(pane).findByRole("button", { name: "More actions" }));
        await user.click(await screen.findByRole("menuitem", { name: "Decline to answer" }));
        const dialog = screen.getByRole("dialog", { name: "Decline to answer" });
        await user.click(within(dialog).getByRole("button", { name: "Decline to answer" }));
        await waitFor(() => expect(declineAsk).toHaveBeenCalledTimes(1));
      },
      restore: () => declineAsk.mockRestore(),
    };
  },
  "Hand-on to the reader": () => {
    const ask = askX({ issue: { assignee: "bob", key: "CORE-1", title: "An issue" } });
    const handed: InboxRow = { ...ask, asked_of: "alice", waiting_on_person: "alice" };
    const sent = Promise.withResolvers<InboxRow>();
    const handAskTo = answerAskHandOns().mockReturnValue(sent.promise);
    const people = mockPeople();
    return {
      after: [handed],
      ask,
      land: async () => {
        sent.resolve(handed);
        await sent.promise;
      },
      press: async (user, pane) => {
        await handOnFromMenu(user, pane, "alice");
        await waitFor(() => expect(handAskTo).toHaveBeenCalledTimes(1));
      },
      restore: () => {
        people.mockRestore();
        handAskTo.mockRestore();
      },
    };
  },
};

const THREAD_TAKE_PLACES = ["reading column", "reading view", "drawer's list"] as const;

test.each(
  (Object.keys(THREAD_TAKES) as ThreadTakeKind[]).flatMap((kind) =>
    THREAD_TAKE_PLACES.filter(
      (place) => kind !== "Assign to me in the head's menu" || place !== "drawer's list"
    ).flatMap((place) =>
      OWN_SEND_SIZES.flatMap((size) =>
        (
          [
            "the landing, then the read",
            "the landing with its own reads, then the read",
            "the read, then the landing",
            "the read of the threads, the landing, then the read of the questions",
          ] as const
        ).map((order) => [kind, place, size, order] as const)
      )
    )
  )
)(
  "the reader's own %s on a question's thread row in the %s with %s listed hands the focus on as the row goes, through %s",
  async (kind, place, size, order) => {
    const user = userEvent.setup();
    const narrow =
      place === "reading view"
        ? setInboxViewport({ width: PHONE_LAYOUT_WIDTH })
        : widenToReadingPane();
    const take = THREAD_TAKES[kind]();
    const ys = size === "two rows" ? [inboxIssue("ask-b", "CORE-2", "Which format?")] : [];
    let asks: readonly InboxRow[] = ys;
    let threads = [
      replyRow("ask-a", {
        issue: { key: "CORE-1", title: "An issue" },
        kind: "ask",
        ref: "/issues/CORE-1/asks/ask-a",
        subject: "Which approach?",
      }),
    ];
    let questions: Promise<void> | undefined;
    const questionsIn = Promise.withResolvers<void>();
    const getInbox = spyOn(api, "getInbox").mockImplementation(async () => {
      await questions;
      return [...asks];
    });
    const listMyReplies = spyOn(api, "listMyReplies").mockImplementation(async () =>
      threadsAnswer(threads)
    );
    const getAsk = mockAskReads([take.ask, ...ys]);
    const getIssue = mockIssueReads();
    const stopFocusFixup = emulateChromiumFocusFixup();
    const drawer = place === "drawer's list";
    const { queryClient, unmount } = renderInbox(drawer ? "/" : "/?item=reply:ask-a", {
      main: true,
      pane: !drawer,
    });
    const readLists = async () => {
      void queryClient.invalidateQueries({ queryKey: inboxThreadsQuery().queryKey });
      void queryClient.invalidateQueries({ queryKey: ["inbox"] });
      await afterFrameAndTasks();
    };
    try {
      const card = drawer
        ? await waitFor(() => shortRow("reply:ask-a"))
        : await screen.findByTestId(place === "reading view" ? "inbox-reading-view" : "inbox-pane");
      await take.press(user, card);
      await afterFrameAndTasks();
      asks = [...take.after, ...ys];
      threads = [];
      if (order.endsWith("then the read of the questions")) questions = questionsIn.promise;
      const landsFirst = order.startsWith("the landing");
      if (!landsFirst) await act(readLists);
      await act(take.land);
      if (order === "the landing with its own reads, then the read") {
        await act(afterFrameAndTasks);
      }
      if (landsFirst) await act(readLists);
      await act(async () => {
        await afterFrameAndTasks();
        questionsIn.resolve();
      });
      await waitFor(() =>
        expect(
          queryClient.isFetching({ queryKey: ["inbox"] }) +
            queryClient.isFetching({ queryKey: inboxThreadsQuery().queryKey })
        ).toBe(0)
      );
      await afterFrameAndTasks();
      expect({ focusLost: focusLost(), rows: rowIds() }).toEqual({
        focusLost: false,
        rows: asks.map(({ id }) => id),
      });
    } finally {
      unmount();
      stopFocusFixup();
      narrow();
      take.restore();
      getIssue.mockRestore();
      getAsk.mockRestore();
      listMyReplies.mockRestore();
      getInbox.mockRestore();
    }
  }
);

test.each(
  OWN_SEND_SIZES.flatMap((size) =>
    (
      [
        "the landing, then the read",
        "the landing with its own reads, then the read",
        "the read, then the landing",
      ] as const
    ).map((order) => [size, order] as const)
  )
)(
  "Decline of a question's own card in the drawer's list with %s listed hands the focus on as the row goes, through %s",
  async (size, order) => {
    const user = userEvent.setup();
    const narrow = widenToReadingPane();
    const take = THREAD_TAKES.Decline();
    const ys = size === "two rows" ? [inboxIssue("ask-b", "CORE-2", "Which format?")] : [];
    let asks: readonly InboxRow[] = [take.ask, ...ys];
    const getInbox = spyOn(api, "getInbox").mockImplementation(async () => [...asks]);
    const getAsk = mockAskReads([take.ask, ...ys]);
    const getIssue = mockIssueReads();
    const stopFocusFixup = emulateChromiumFocusFixup();
    const { queryClient, unmount } = renderInbox("/", { main: true, pane: false });
    const readList = async () => {
      void queryClient.invalidateQueries({ queryKey: ["inbox"] });
      await afterFrameAndTasks();
    };
    try {
      const card = await waitFor(() => shortRow("ask-a"));
      await take.press(user, card);
      await afterFrameAndTasks();
      asks = ys;
      if (order === "the read, then the landing") await act(readList);
      await act(take.land);
      if (order === "the landing with its own reads, then the read") {
        await act(afterFrameAndTasks);
      }
      if (order !== "the read, then the landing") await act(readList);
      await waitFor(() => expect(rowIds()).toEqual(ys.map(({ id }) => id)));
      await act(afterFrameAndTasks);
      expect(focusLost()).toBe(false);
    } finally {
      unmount();
      stopFocusFixup();
      narrow();
      take.restore();
      getIssue.mockRestore();
      getAsk.mockRestore();
      getInbox.mockRestore();
    }
  }
);

test.each(
  (["column", "view"] as const).flatMap((layout) =>
    OWN_SEND_SIZES.map((size) => [layout, size] as const)
  )
)(
  "Cancel of an answer change in the reading %s with %s listed, and then another tab's answer that takes the thread's row, moves nobody",
  async (layout, size) => {
    const user = userEvent.setup();
    const narrow =
      layout === "column" ? widenToReadingPane() : setInboxViewport({ width: PHONE_LAYOUT_WIDTH });
    const ys = size === "two rows" ? [inboxIssue("ask-b", "CORE-2", "Which format?")] : [];
    const { ask, thread } = answeredAskThread("alice");
    let threads = [thread];
    const getInbox = spyOn(api, "getInbox").mockImplementation(async () => [...ys]);
    const listMyReplies = spyOn(api, "listMyReplies").mockImplementation(async () =>
      threadsAnswer(threads)
    );
    const getAsk = mockAskReads([ask, ...ys]);
    const getIssue = mockIssueReads();
    const { queryClient, unmount } = renderInbox("/?item=reply:ask-done", { main: true });
    try {
      const pane = await screen.findByTestId(
        layout === "column" ? "inbox-pane" : "inbox-reading-view"
      );
      await user.click(await within(pane).findByRole("button", { name: "Change answer" }));
      await user.click(await within(pane).findByRole("radio", { name: "Hold" }));
      await user.click(within(pane).getByRole("button", { name: "Cancel" }));
      await waitFor(() =>
        expect(within(pane).getByRole("button", { name: "Change answer" })).toHaveFocus()
      );
      await afterFrameAndTasks();

      threads = [];
      await act(async () => {
        await queryClient.invalidateQueries({ queryKey: inboxThreadsQuery().queryKey });
      });
      await waitFor(() => expect(rowIds()).toEqual(ys.map(({ id }) => id)));
      await afterFrameAndTasks();
      expect(document.activeElement).toBe(document.body);
    } finally {
      unmount();
      narrow();
      getIssue.mockRestore();
      getAsk.mockRestore();
      listMyReplies.mockRestore();
      getInbox.mockRestore();
    }
  }
);

const CHECK_IN_TURNS = {
  "Turn off": {
    press: async (user: UserEvent, pane: HTMLElement) => {
      const foot = await waitFor(() => {
        const control = pane.querySelector<HTMLElement>("[data-check-in-foot-line] button");
        if (control === null) throw new Error("the thread drew no check-in under it");
        return control;
      });
      await user.click(foot);
      await user.click(await screen.findByRole("menuitem", { name: "Turn off" }));
    },
    type: "check-in",
  },
  "Turn on": {
    press: async (user: UserEvent, pane: HTMLElement) => {
      await user.click(within(pane).getByRole("button", { name: "More" }));
      const offer = await screen.findByRole("group", { name: /^Get a check-in from / });
      const [first] = within(offer).getAllByRole("menuitem");
      if (first === undefined) throw new Error("the menu offered no check-in");
      await user.click(first);
    },
    type: "reply",
  },
} as const;

function threadRead(id: string, issueKey: string): CommentRead {
  const root: Comment = { ...postedComment(issueKey, id, `Root of ${id}`), ask_id: null, id };
  return {
    comment: root,
    replies: [
      { ...root, author: { id: "planner", kind: "session" }, id: `${id}-reply`, reply_to: id },
    ],
  };
}

function checkInPart(issueKey: string, threadId: string): IssueCheckInPart {
  return {
    check_in: {
      id: `check-in-${issueKey}`,
      interval_hours: 4,
      mark: { kind: "", since: null },
      next_due_at: "2026-10-12T16:00:00Z",
      now: "2026-10-12T12:00:00Z",
      owner: "alice",
      prompt: "What is ready?",
      session_id: "planner",
      session_title: "Planner",
      state: "active",
      thread_id: threadId,
    },
  };
}

test.each(
  (Object.keys(CHECK_IN_TURNS) as (keyof typeof CHECK_IN_TURNS)[]).flatMap((turn) =>
    (["column", "view"] as const).flatMap((layout) =>
      OWN_SEND_SIZES.flatMap((size) =>
        (["the landing, then the read", "the read, then the landing"] as const).map(
          (order) => [turn, CHECK_IN_TURNS[turn].type, layout, size, order] as const
        )
      )
    )
  )
)(
  "%s of a thread's check-in, which takes the row out of type=%s, in the reading %s with %s listed hands the focus on, through %s",
  async (turn, type, layout, size, order) => {
    const user = userEvent.setup();
    const narrow =
      layout === "column" ? widenToReadingPane() : setInboxViewport({ width: PHONE_LAYOUT_WIDTH });
    const startsOn = turn === "Turn off";
    let on = startsOn;
    const row = (id: string, key: string, checked: boolean) =>
      replyRow(id, {
        issue: { key, title: `Issue ${key}` },
        ref: `/issues/${key}/comments/${id}`,
        subject: id,
        ...(checked
          ? {
              check_in: {
                id: `check-in-${key}`,
                mark: { kind: "", since: null },
                next_due_at: null,
                state: "active",
              },
            }
          : {}),
      });
    const ys = size === "two rows" ? [row("other", "CORE-2", startsOn)] : [];
    const threads = () => [row("quiet", "CORE-1", on), ...ys];
    const getMyInbox = spyOn(api, "getMyInbox").mockImplementation(async (query) => {
      const read = await answerMyInbox(query);
      if (!query?.check_ins) return read;
      const checked = threads().filter((thread) => thread.check_in !== undefined);
      return {
        ...read,
        answer: {
          ...read.answer,
          items: checked.map((thread) => ({
            at: read.asOf,
            kind: "thread",
            labels: [],
            thread: { ...thread, issue_status: "todo" },
            type: "thread",
          })),
          total: checked.length,
        },
      };
    });
    const listMyReplies = spyOn(api, "listMyReplies").mockImplementation(async () =>
      threadsAnswer(threads())
    );
    const getIssue = mockIssueReads();
    const comments = mockCommentThreadReads([
      threadRead("quiet", "CORE-1"),
      threadRead("other", "CORE-2"),
    ]);
    const getCheckIn = spyOn(api, "getIssueCheckIn").mockImplementation(async (issueKey) => {
      if (issueKey === "CORE-1") return on ? checkInPart(issueKey, "quiet") : { check_in: null };
      return startsOn ? checkInPart(issueKey, "other") : { check_in: null };
    });
    const reminders = spyOn(api, "getIssueCheckInReminders").mockResolvedValue({ reminders: [] });
    const sent = Promise.withResolvers<void>();
    const turned = async () => {
      await sent.promise;
      on = !startsOn;
      return on ? checkInPart("CORE-1", "quiet") : { check_in: null };
    };
    const remove = spyOn(api, "removeIssueCheckIn").mockImplementation(turned);
    const put = spyOn(api, "putIssueCheckIn").mockImplementation(turned);
    const stopFocusFixup = emulateChromiumFocusFixup();
    const { queryClient, unmount } = renderInbox(`/?type=${type}`, { main: true });
    try {
      await waitFor(() => expect(rowIds()).toContain("reply:quiet"));
      await user.click(shortRow("reply:quiet"));
      const pane = await screen.findByTestId(
        layout === "column" ? "inbox-pane" : "inbox-reading-view"
      );
      await CHECK_IN_TURNS[turn].press(user, pane);
      await waitFor(() => expect(remove.mock.calls.length + put.mock.calls.length).toBe(1));
      await afterFrameAndTasks();
      if (order === "the read, then the landing") {
        on = !startsOn;
        await act(async () => {
          await queryClient.invalidateQueries({ queryKey: inboxThreadsKey });
        });
        await act(afterFrameAndTasks);
      }
      await act(async () => {
        sent.resolve();
        await afterFrameAndTasks();
      });
      await waitFor(() => expect(rowIds()).toEqual(size === "two rows" ? ["reply:other"] : []));
      await act(afterFrameAndTasks);
      expect(focusLost()).toBe(false);
    } finally {
      unmount();
      stopFocusFixup();
      narrow();
      for (const mock of [
        put,
        remove,
        reminders,
        getCheckIn,
        comments,
        getIssue,
        listMyReplies,
        getMyInbox,
      ]) {
        mock.mockRestore();
      }
    }
  }
);

type OwnTakeKind = "an Assign to me" | "a hand-on" | "a question back";

interface OwnTake {
  readonly asks: readonly InboxRow[];
  readonly after: readonly InboxRow[];
  readonly route: string;
  readonly press: (user: UserEvent, pane: HTMLElement) => Promise<void>;
  readonly readFirst: boolean;
  readonly land: () => Promise<void>;
  readonly restore: () => void;
}

const OWN_TAKES: Record<OwnTakeKind, (twoRows: boolean) => OwnTake> = {
  "an Assign to me": (twoRows) => {
    const x = askX({ issue: { assignee: null, key: "CORE-1", title: "Nobody's issue" } }, null);
    const y = issueAsk(
      {
        id: "ask-b",
        issue: { assignee: null, key: "CORE-2", title: "Nobody's other issue" },
        issue_key: "CORE-2",
        question: "Which format?",
      },
      null
    );
    const ys = twoRows ? [y] : [];
    const save = Promise.withResolvers<Issue>();
    const patchIssue = answerIssuePatches().mockReturnValue(save.promise);
    const getAsk = mockAskReads([x, y]);
    return {
      after: [
        {
          ...x,
          issue: { assignee: "alice", key: "CORE-1", title: "Nobody's issue" },
          waiting_on_person: "alice",
        },
        ...ys,
      ],
      asks: [x, ...ys],
      land: async () => {
        save.resolve(narrowIssueOf(x, "alice"));
        await save.promise;
      },
      press: async (user, pane) => {
        await user.click(within(pane).getByRole("button", { name: "Assign CORE-1 to me" }));
        await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
      },
      readFirst: false,
      restore: () => {
        getAsk.mockRestore();
        patchIssue.mockRestore();
      },
      route: "/?assignee=unassigned",
    };
  },
  "a hand-on": (twoRows) => {
    const x = inboxIssue("ask-a", "CORE-1", "Which approach?", {
      asked_of: "alice",
      issue: { assignee: "bob", key: "CORE-1", title: "Bob's issue" },
    });
    const y = inboxIssue("ask-b", "CORE-2", "Which format?");
    const ys = twoRows ? [y] : [];
    const handedBack: InboxRow = { ...x, asked_of: null, waiting_on_person: "bob" };
    const handOn = Promise.withResolvers<InboxRow>();
    const handAskTo = answerAskHandOns().mockReturnValue(handOn.promise);
    const people = mockPeople();
    const getAsk = mockAskReads([x, y]);
    return {
      after: [handedBack, ...ys],
      asks: [x, ...ys],
      land: async () => {
        handOn.resolve(handedBack);
        await handOn.promise;
      },
      press: async (user, pane) => {
        await handOnFromMenu(user, pane, "bob");
        await waitFor(() => expect(handAskTo).toHaveBeenCalledTimes(1));
      },
      readFirst: false,
      restore: () => {
        getAsk.mockRestore();
        people.mockRestore();
        handAskTo.mockRestore();
      },
      route: "/",
    };
  },
  "a question back": (twoRows) => {
    const x = inboxIssue("ask-a", "CORE-1", "Which approach?");
    const y = inboxIssue("ask-b", "CORE-2", "Which format?");
    const ys = twoRows ? [y] : [];
    const sent = Promise.withResolvers<Comment>();
    const createComment = answerIssueComments().mockReturnValue(sent.promise);
    const getAsk = mockAskReads([x, y]);
    return {
      after: ys,
      asks: [x, ...ys],
      land: async () => {
        sent.resolve(postedComment("CORE-1", "ask-a", "Ship what, exactly?"));
        await sent.promise;
      },
      press: async (user, pane) => {
        await user.click(within(pane).getByLabelText("Your answer"));
        await user.paste("Ship what, exactly?");
        await user.click(within(pane).getByRole("button", { name: "Answer" }));
        const askBack = await within(pane).findByRole("button", { name: "Ask back instead" });
        act(() => askBack.focus());
        await user.keyboard("{Enter}");
        await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
      },
      readFirst: true,
      restore: () => {
        getAsk.mockRestore();
        createComment.mockRestore();
      },
      route: "/",
    };
  },
};

test.each(
  (Object.keys(OWN_TAKES) as OwnTakeKind[]).flatMap((kind) =>
    OWN_SEND_SIZES.map((size) => [kind, size] as const)
  )
)(
  "the reader's own %s from the reading column with %s listed, whose landing takes its row, hands the focus on as the row goes",
  async (kind, size) => {
    const user = userEvent.setup();
    const narrow = widenToReadingPane();
    const take = OWN_TAKES[kind](size === "two rows");
    let served = take.asks;
    const getInbox = spyOn(api, "getInbox").mockImplementation(async () => [...served]);
    const getIssue = mockIssueReads();
    const { queryClient, unmount } = renderInbox(take.route, { main: true });
    const readsSettled = () => expect(queryClient.isFetching({ queryKey: ["inbox"] })).toBe(0);
    try {
      const pane = await screen.findByTestId("inbox-pane");
      await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
      await take.press(user, pane);
      await afterFrameAndTasks();
      expect(pane.contains(document.activeElement)).toBe(true);

      served = take.after;
      if (take.readFirst) {
        await act(async () => {
          await queryClient.invalidateQueries({ queryKey: ["inbox"] });
        });
        await waitFor(readsSettled);
        expect(rowIds()).toContain("ask-a");
      }
      await act(take.land);
      await waitFor(() => expect(rowIds()).toEqual(size === "two rows" ? ["ask-b"] : []));
      await waitFor(readsSettled);
      await afterFrameAndTasks();
      expect({
        focused: document.activeElement?.getAttribute("data-testid"),
        selected: selectedIds(),
      }).toEqual(
        size === "two rows"
          ? { focused: "inbox-pane-scroller", selected: ["ask-b"] }
          : { focused: "inbox-list", selected: [] }
      );
    } finally {
      unmount();
      narrow();
      take.restore();
      getIssue.mockRestore();
      getInbox.mockRestore();
    }
  }
);

test("below the split width the reader's own question back from the reading view with another row listed moves the view to that row and hands the focus to its scroller", async () => {
  const user = userEvent.setup();
  const take = OWN_TAKES["a question back"](true);
  let served = take.asks;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => [...served]);
  const getIssue = mockIssueReads();
  const restoreWidth = setInboxViewport({ width: PHONE_LAYOUT_WIDTH });
  const { queryClient, unmount } = renderInbox(take.route, { main: true });
  const readsSettled = () => expect(queryClient.isFetching({ queryKey: ["inbox"] })).toBe(0);
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    await user.click(shortRow("ask-a"));
    await waitFor(() => expect(address()).toBe("/?item=ask-a"));
    const pane = await within(screen.getByTestId("inbox-reading-view")).findByTestId("inbox-pane");
    await take.press(user, pane);
    await afterFrameAndTasks();
    expect(pane.contains(document.activeElement)).toBe(true);

    served = take.after;
    await act(async () => {
      await queryClient.invalidateQueries({ queryKey: ["inbox"] });
    });
    await waitFor(readsSettled);
    expect(rowIds()).toContain("ask-a");
    await act(take.land);
    await waitFor(() => expect(rowIds()).toEqual(["ask-b"]));
    await waitFor(readsSettled);
    await afterFrameAndTasks();
    expect(address()).toBe("/?item=ask-b");
    expect({
      focused: document.activeElement?.getAttribute("data-testid"),
      left: screen.queryByText("This item left your Inbox.") !== null,
      shows: within(screen.getByTestId("inbox-pane")).queryByTestId("ask-ask-b") !== null,
    }).toEqual({ focused: "inbox-pane-scroller", left: false, shows: true });
  } finally {
    unmount();
    restoreWidth();
    take.restore();
    getIssue.mockRestore();
    getInbox.mockRestore();
  }
});
