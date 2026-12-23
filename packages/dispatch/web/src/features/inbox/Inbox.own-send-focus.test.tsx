import { afterEach, beforeAll, expect, setSystemTime, spyOn, test } from "bun:test";
import { act, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import { afterFrameAndTasks, holdFrames } from "../../__tests__/frames";
import { heldNotDisabled } from "../../__tests__/held-press";
import {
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
import { watchMoves } from "../../__tests__/laid-out-rows";
import { type WatchedScroll, watchScrolls } from "../../__tests__/scroll-box";
import {
  answerAskAnswers,
  answerAskHandOns,
  answerAskSnoozes,
  answerAskUnsnoozes,
  answerIssueComments,
  answerIssuePatches,
} from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import { askThreadQuery, inboxThreadsQuery } from "../../api/queries";
import type { AskSnooze, Comment, InboxRow, Issue, MyReplyRow } from "../../api/types";
import { focusLost, pressMadeIn } from "../../components/focus-place";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { replyRow } from "../threads/replies-fixture";
import {
  installInboxApiMocks,
  issueAsk,
  mockAskReads,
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
  renderInbox,
  rowIds,
  selectedIds,
  shortRow,
  soon,
  widenToReadingPane,
} from "./inbox-page-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

// A test that reaches its deadline may not reach the cleanup that restores its clock.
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
  const answerAsk = answerAskAnswers().mockReturnValue(response.promise);
  const createComment = answerIssueComments()
    .mockReturnValueOnce(refusal.promise)
    .mockReturnValueOnce(retried.promise);
  const { unmount } = renderInbox("/", { pane: false });
  try {
    const card = within(await screen.findByTestId("ask-ask-a"));
    await user.click(card.getByLabelText("Ask a question back"));
    await user.paste("Which shipment?");
    // The ask offers options and none is picked, so the split button's action reads Ask back.
    await user.click(card.getByRole("button", { name: "Ask back" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    await act(async () => {
      refusal.reject(new ApiError(400, { error: "Dispatch refused this comment." }));
      await refusal.promise.catch(() => undefined);
    });
    const alert = await card.findByRole("alert");
    expect(alert).toHaveTextContent("Could not send your clarification.");
    // Picking an option makes the action Answer. The box still holds the refused question back's
    // words, which Answer refuses as an answer, so the reader clears them: the pick is the answer.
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
    // An option is picked, so the action is Answer and the box is the answer's, whatever the
    // Retry of the older question back does.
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
    expect(card.getByRole("alert")).toHaveTextContent("Could not send your clarification.");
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
    // No optimistic removal: the read still lists the ask while the POST is out.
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

// An own Answer sent from the column, whose row the list holds past a live read once the reader
// has picked another row, keeps that row when the reader picks it again: the write is still out,
// so the row stays where they saw it, with the focus the click gave it, until the write lands. It
// then follows the read, and the focus goes to the column's own focus stop rather than to the
// body.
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

// An own Reply on an ask's thread keeps its row: Dispatch keeps the thread in the reader's Inbox
// after their reply, so a live read while the write is out and the write's own read-back both
// list it, the read-back drawing it read. The row stays where the reader saw it, drawn read, with
// the selection on it and its thread in the reading column, or below 1280 px in the reading view.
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

// An own Reply keeps its form, so its form going while the Reply is out is no act of the
// reader's: here another session reopens the ask, whose open state takes no reply (`AskThread`'s
// `takesReply`), as the read of the ask that a live update brings says, while the thread stays
// listed. The focus the Reply's held button had stays on the body and nothing scrolls, in the
// reading column and below 1280 px in the reading view, whose own stop an own Send that takes its
// row lands on (`own-send-landing.ts`'s `canLand`).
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

// Below 1280 px the same holds of an own Answer sent from X's reading view, with X the only row or
// beside Y: whether the reader stays in the view, or goes Back to the Inbox list, whose return puts
// the focus on X's row, before the read that takes X away.
test.each(viewOwnSendOrders)(
  "an own %s from the reading view below 1280 px with %s listed, its reads adopted %s, places the focus and lists its row by the rules through %s",
  async (send, size, timing, _title, order, expected) => {
    await ownSendThrough("view", size, send, timing, order, expected);
  }
);

// An own Answer, or an own Reply on an ask's thread, from X's column, X the only row or beside Y:
// the reader back on X's row, a live read takes that row while the write is out, then the write is
// refused and X's column goes. The Answer's write takes its row, so at the read the column's stop
// takes the focus; a Reply keeps its row, so the read is another write's and the focus stays on the
// body from it on. The refusal is a loss none of the reader's either way, so the focus stays on
// the body and nothing scrolls (`components/focus-place.ts`'s doc has the rule).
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

// An own Reply on an ask's thread from X's column or reading view, the focus kept on its Send, X the
// only row or beside Y, when another tab dismisses the thread: a Reply keeps its thread, so the read
// that leaves X out is that Dismiss's, whether it comes while the write is out or after its
// read-back. Once X's column or view goes, the focus stays on the body and nothing scrolls
// (`components/focus-place.ts`'s doc has the rule).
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

// An own Answer, or an own Reply on an ask's thread, from X's column, the focus kept on its Send, X
// the only row or beside Y: a live read takes X while the write is out, then the write is refused
// and X's column goes. A refused write takes nothing, so its press, which stays live through the
// refusal, is no cause of that loss: the focus stays on the body and nothing scrolls
// (`components/focus-place.ts`'s doc has the rule).
test.each(
  (["Answer", "Reply"] as const).flatMap((send) =>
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

// An own Answer beside Y, its row taken from the reader's focus by a live read while the write is
// out, then its answer, whose read-back is held, `j` from the column's stop, which steps the column
// on to Y, and another session's withdrawal of Y, which takes the column away: a loss none of the
// reader's, so the focus stays on the body and nothing scrolls (`components/focus-place.ts`'s doc
// has the rule).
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

// Below 1280 px, the reader sends an own Answer from X's reading view and goes Back to the Inbox
// list, whose return puts the focus on X's row. The read the write's answer brings takes X away
// under that focus, which goes where X stood: the next row's own stop, else the row before it,
// else the list's own stop.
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
  "below 1280 px, an own Answer's row that leaves after Back to the Inbox list hands its focus to $at",
  async ({ listed, lands, sent }) => {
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
      answerAsk.mockRestore();
      getIssue.mockRestore();
      getAsk.mockRestore();
      getInbox.mockRestore();
    }
  }
);

/** A thread's own composer Send, its write held until `land`: Dispatch lists the comment thread
 *  `comment-1` (`reply:comment-1`) above the ask `ask-b`, with each card's issue, comments and
 *  agents, the thread unread until `land` answers the reader's reply in it, and read in every read
 *  after that, as Dispatch keeps the thread in the Inbox and moves its read mark to the reply.
 *  `sendFromColumn` waits for both rows, picks the thread's row and sends the reader's reply from
 *  the box of its reading column, until the write is out. `leaveThreadOut` has every read from
 *  then on leave the thread out, as Dispatch reads it once the reader has dismissed it elsewhere:
 *  their own reply keeps it in the Inbox. A case waits on `createComment` and `listMyReplies`, and
 *  `restore` puts every read back, as the function `listThreads` answers does. */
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

// A thread's own composer Send from the column, its write still out: the reader picked another row
// and came back to the thread's row by a pick, so the focus is on that row as a read that leaves
// the thread out - the reader dismissed it in another tab meanwhile - takes it away. A reply keeps
// its thread, so that read is the Dismiss's, not the Send's: the focus stays on the page's body
// and nothing scrolls, and the write's answer moves nothing either (`components/focus-place.ts`'s
// doc has the rule).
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

// A thread's own composer Send from the column, its Send still holding the focus while the write is
// out, when the reader dismisses the thread in another tab: a reply keeps its thread, so the read
// that leaves the thread out is no doing of this Send's. Once the write answers and the column moves
// on to the next row, the focus stays on the page's body and nothing scrolls
// (`components/focus-place.ts`'s doc has the rule).
test("a thread's own Send from the reading column, its thread dismissed elsewhere while the write is out, leaves the focus on the body as the column moves on", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const own = heldThreadSend();
  const scrolls: WatchedScroll[] = [];
  const stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
  const { queryClient, unmount } = renderInbox();
  try {
    await own.sendFromColumn(user);
    const send = within(screen.getByTestId("inbox-pane")).getByRole("button", {
      name: /^(Send|Sending…)$/,
    });
    expect(send).toHaveFocus();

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
    narrow();
    own.restore();
  }
});

// A thread's own composer Send from the column, its read-back taken in after a press: the pointer
// travels over the list and presses it before the write's answer comes, and holds the press while
// that answer and its read-back settle, Dispatch's read-back listing the thread still, read, since
// a reply keeps its thread in the Inbox. A press made during the pointer's travel keeps the list's
// read until after `pointerup` (`useMotionHold`). The focus is on the column's Send, off the
// list's rows, so the press goes down between the rows and puts the focus on the page's `main`
// (`pressOverList`). Once the reader lets go, the list takes that read in: the row stays, with the
// selection and the column on it. The reader's own press took the focus, so it stays where that
// press put it, and nothing moves it or scrolls.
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

// A thread card's own composer Send in the drawer (`pane={false}`), which draws the thread's box
// in its row: Dispatch's read-back after the write's answer lists the thread still, read, since a
// reply keeps its thread in the Inbox, and the list takes that read in at once, later or after a
// press (`OwnSendTiming`). The focus is on the box's own Send, in the row, so that press goes down
// on the Send and leaves the focus on it (`pressOverList`). Before and after the list takes the
// read in, it draws the row with its box, and the focus stays on the box's Send, never on the
// body.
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

/** A press of the reader's in the reading column or view of X that is still live as another tab
 *  takes X out of the Inbox, and that records no act of theirs that takes X: an answer change, an
 *  Unfollow or an Unsubscribe out, an Un-snooze out, an Assign to me, a Snooze or a hand-on that
 *  Dispatch refuses, a Snooze whose refusal one commit draws with the live read, a click on no
 *  control while a Reply is out, and a composer Reply waiting on the state of the session its
 *  draft names or out. A question back is none of these: out or landed it hands the turn to the
 *  asker and takes X, as an Assign to me or a hand-on does (`OWN_TAKES` below), and one Dispatch
 *  refuses keeps its question in the column while the reader's focus is in it, so X is not lost. */
type LivePressKind =
  | "an answer change out on an answered ask"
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

/** One `LivePressKind` on X, listed alone or above the other row Y. */
interface LivePress {
  /** What Dispatch lists at first: X among the asks or the threads, and Y among the asks. */
  readonly asks: readonly InboxRow[];
  readonly threads: readonly MyReplyRow[];
  /** Where the Inbox opens: an Assign to me is drawn for a row nobody holds, which the reader's
   *  own list does not hold. */
  readonly route: string;
  /** X's row id. */
  readonly x: string;
  /** What the reader does in the list before X's row is drawn: Snoozed, which holds a snoozed X,
   *  is shut. */
  readonly reach?: (user: UserEvent) => Promise<void>;
  /** The reader's press in X's column or view, until its write is out. */
  readonly press: (user: UserEvent, pane: HTMLElement) => Promise<void>;
  /** Where that press stays live while its write is out, where that is not X's column or view: a
   *  press in a confirm dialog moves, as the dialog closes, to the control that opened it
   *  (`useDialog`), which for an Unfollow or an Unsubscribe stands in the Recipients section. */
  readonly pressedIn?: () => Element;
  /** Dispatch's refusal of the press's write, in a commit of its own just before the live read: a
   *  refused press is live only until a frame and a task after its refusal, and a Snooze, an
   *  Assign to me or a hand-on out is the reader's own record of taking X. */
  readonly refuse?: () => Promise<void>;
  /** Dispatch's refusal of the press's write in the act of the live read, so that one commit
   *  draws both. */
  readonly refuseWithRead?: () => Promise<void>;
  /** Dispatch's answer to the press's write once the live read is in: a write out keeps X where
   *  the reader saw it until it answers. */
  readonly answer?: () => Promise<void>;
  /** What the reader does just before that answer, in the same act: a press that holds nothing
   *  is live only for a frame and a task. */
  readonly beforeAnswer?: (pane: HTMLElement) => void;
  readonly restore: () => void;
}

/** The comment thread `comment-1` on CORE-1 and its root comment, bob's, with a composer Reply
 *  in its column whose POST answers when `land` does (`heldThreadSend`). */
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

/** The thread of the ask `ask-done` on CORE-3, answered by `by` with Ship of Ship and Hold. */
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

/** The ask X, `ask-a` on CORE-1, as `issueAsk` draws it with `overrides`. */
function askX(overrides: Partial<InboxRow> = {}, projectDefault?: string | null): InboxRow {
  return issueAsk({ id: "ask-a", question: "Which approach?", ...overrides }, projectDefault);
}

/** The session that follows X, as the Inbox's read of X (`thread`) and its thread read list it. */
const X_FOLLOWER = { session_id: "0123456789abcdef", since: "2026-09-14T10:00:00Z" };

/** An ask's thread read as `mockAskReads` answers it, with the ask X followed by `X_FOLLOWER`. */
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

/** Opens the recipients of X's card, behind its asker's chevron (`AskAsker`), and confirms the
 *  removal `remove` names, of the session `list` lists. */
async function removeRecipient(
  user: UserEvent,
  pane: HTMLElement,
  list: string,
  remove: "Unfollow" | "Unsubscribe"
): Promise<void> {
  const asker = pane.querySelector("[data-ask-asker-name]")?.closest("button");
  if (asker == null) throw new Error("X's card draws no asker control");
  await user.click(asker);
  const recipients = await screen.findByRole("region", { name: "Recipients" });
  const listed = await within(recipients).findByRole("list", { name: list });
  await user.click(within(listed).getByRole("button", { name: remove }));
  await user.click(
    within(screen.getByRole("dialog", { name: remove })).getByRole("button", { name: "Confirm" })
  );
}

/** Each `LivePressKind` on X, beside the rows `ys` (Y, or none). */
const LIVE_PRESSES: Record<LivePressKind, (ys: readonly InboxRow[]) => LivePress> = {
  "an answer change out on an answered ask": (ys) => {
    const { ask, thread } = answeredAskThread("alice");
    const change = Promise.withResolvers<InboxRow>();
    const answerAsk = answerAskAnswers().mockReturnValue(change.promise);
    const getAsk = mockAskReads([ask, ...ys]);
    return {
      answer: async () => {
        change.resolve({
          ...ask,
          answer: { at: "2026-09-11T04:00:00Z", selected: ["Hold"], text: "", user: "alice" },
        });
        await change.promise;
      },
      asks: ys,
      press: async (user, pane) => {
        await user.click(await within(pane).findByRole("button", { name: "Change answer" }));
        await user.click(await within(pane).findByRole("radio", { name: "Hold" }));
        await user.click(within(pane).getByRole("button", { name: "Save answer" }));
        await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
      },
      restore: () => {
        getAsk.mockRestore();
        answerAsk.mockRestore();
      },
      route: "/",
      threads: [thread],
      x: "reply:ask-done",
    };
  },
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
    mocks.getIssueSubscribers.mockResolvedValue([
      {
        last_seen: Date.now(),
        live: true,
        removable: true,
        session_id: "b0b0b0b0b0b0b0b0",
        title: "Platform PO",
        topics: ["notifications.dispatch.issue.CORE-1.>"],
      },
    ]);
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
        await user.click(within(pane).getByRole("button", { name: "Assign CORE-1 to me" }));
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
    const snoozed = Promise.withResolvers<AskSnooze>();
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
      // A click on the question's words, which take no focus: the press focuses the column's own
      // stop around them, as an engine does (`PRESS_FOCUSABLE`), and holds nothing.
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
    // The draft names a session no read of the page has answered for, and the reads of the
    // sessions never answer, so the Send waits on that session's state and posts nothing.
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

/** Runs `kind` (`LIVE_PRESSES`) in X's reading column or view (`layout`), X listed alone or
 *  above Y (`size`), inside the page's `main`: the reader picks X and presses, and with that
 *  press live in the column or view (`pressMadeIn`), its write out or refused - in a commit of
 *  its own before the next frame (`holdFrames`), or in the read's own commit - another tab takes
 *  X out of the Inbox, which the next live read of the Inbox says. That read moves the
 *  focus nowhere: it stays where it was while that element is in the page, else falls to the
 *  body. Where the press's write is still out, which keeps X where the reader saw it, Dispatch
 *  then lands it, the press still live. The press records no act of the reader's that takes X,
 *  so once X has left, the focus is on the body, and from the live read on nothing has scrolled
 *  (`components/focus-place.ts`'s doc has the rule). With `steppedAway`, the reader first steps
 *  from X to Y with `j` or `k` and picks X again with the pointer, so the read that hands the
 *  selection on to Y once X leaves matches that earlier step, which the pick has ended. */
async function livePressThenTakenElsewhere(
  kind: LivePressKind,
  layout: "column" | "view",
  size: OwnSendSize,
  steppedAway = false
): Promise<void> {
  const user = userEvent.setup();
  const narrow = layout === "column" ? widenToReadingPane() : () => {};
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
  /** Whether the Inbox's own reads have settled: a read of the sessions may never answer. */
  const readsSettled = () =>
    expect(
      queryClient.isFetching({ queryKey: ["inbox"] }) +
        queryClient.isFetching({ queryKey: inboxThreadsQuery().queryKey })
    ).toBe(0);
  /** Whether the list still draws X, or the column or view still shows it: a write of the
   *  reader's own that is out can keep it there. */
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
    await live.press(user, pane);
    await afterFrameAndTasks();

    stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
    asks = ys;
    threads = [];
    const focused = document.activeElement;
    const reads = getInbox.mock.calls.length + listMyReplies.mock.calls.length;
    let letFramesGo: (() => Promise<void>) | undefined;
    try {
      if (live.refuse !== undefined) {
        letFramesGo = holdFrames();
        await act(live.refuse);
      }
      await act(async () => {
        await live.refuseWithRead?.();
        expect(pressMadeIn(live.pressedIn?.() ?? pane)).toBe(true);
        await queryClient.invalidateQueries({ queryKey: ["inbox"] });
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
      // A press that holds nothing is the reader's only while X is still where they saw it.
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
    unmount();
    stopWatching();
    narrow();
    live.restore();
    getIssue.mockRestore();
    listMyReplies.mockRestore();
    getInbox.mockRestore();
  }
}

// A press of the reader's in X's reading column, or below 1280 px its reading view, with X the
// only row or above Y, that is still live as another tab takes X out of the Inbox, and that
// records no act of the reader's that takes X (`LivePressKind`): a live press is no cause of that
// loss, so the focus stays on the body and nothing scrolls, whether X leaves at the live read or,
// held by its write, as Dispatch answers that write (`components/focus-place.ts`'s doc has the
// rule).
test.each(
  (Object.keys(LIVE_PRESSES) as LivePressKind[]).flatMap((kind) =>
    (["column", "view"] as const).flatMap((layout) =>
      OWN_SEND_SIZES.map(
        (size) =>
          [
            kind,
            layout === "column" ? "reading column" : "reading view below 1280 px",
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

// The same presses in X's reading column beside Y, after the reader stepped from X to Y with `j`
// or `k` and picked X again with the pointer: the pick ends that step's record, so the read that
// hands the selection on to Y once another tab takes X out is no step of the reader's, and the
// focus stays on the body and nothing scrolls (`components/focus-place.ts`'s doc has the rule).
test.each(Object.keys(LIVE_PRESSES) as LivePressKind[])(
  "%s in the reading column beside a row the reader stepped to and came back from by a pick, its row taken by another tab's live read, leaves the focus on the body and scrolls nothing",
  async (kind) => {
    await livePressThenTakenElsewhere(kind, "column", "two rows", true);
  }
);

/** A write of the reader's own from X's reading column that takes X out of their Inbox once it
 *  lands: an Assign to me under the Unassigned filter, a hand-on to bob, and a question back sent
 *  from the keyboard, which hands the turn to the asker. */
type OwnTakeKind = "an Assign to me" | "a hand-on" | "a question back";

/** One `OwnTakeKind` on X, listed alone or above the other row Y. */
interface OwnTake {
  /** What Dispatch lists at first: X, then Y where Y is listed. */
  readonly asks: readonly InboxRow[];
  /** What Dispatch lists once the write has taken X out of the reader's Inbox. */
  readonly after: readonly InboxRow[];
  /** Where the Inbox opens: an Assign to me is drawn only for a row nobody holds. */
  readonly route: string;
  /** The reader's press in X's column, until its write is out. */
  readonly press: (user: UserEvent, pane: HTMLElement) => Promise<void>;
  /** Whether a read leaves X out while the write is out, which then keeps X where the reader saw
   *  it, as a read that says the asker holds the turn can before Dispatch answers a question
   *  back. Otherwise the read after the landing leaves X out. */
  readonly readFirst: boolean;
  /** Dispatch lands the press's write. */
  readonly land: () => Promise<void>;
  readonly restore: () => void;
}

/** Each `OwnTakeKind` on X, with Y listed below it where `twoRows`. */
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

// The reader's own Assign to me, hand-on or question back from X's reading column, with X the only
// row or above Y: its landing takes X out of their Inbox, so that loss is the reader's, and the
// focus their press left in the column goes on as the row goes - to the column's stop of the
// question the selection moves to, or with no row left to the list's own stop - never to the
// body (`components/focus-place.ts`'s doc has the rule).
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

// Below 1280 px the same question back from X's reading view, with Y listed below X: its landing
// takes X out of the reader's Inbox, which is their own act, so the view moves on to Y, as after
// an Assign to me or a hand-on, rather than bringing the list back to say X left, and the focus
// their press left in the view goes to Y's scroller.
test("below 1280 px the reader's own question back from the reading view with another row listed moves the view to that row and hands the focus to its scroller", async () => {
  const user = userEvent.setup();
  const take = OWN_TAKES["a question back"](true);
  let served = take.asks;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => [...served]);
  const getIssue = mockIssueReads();
  const { queryClient, unmount } = renderInbox(take.route, { main: true });
  const readsSettled = () => expect(queryClient.isFetching({ queryKey: ["inbox"] })).toBe(0);
  try {
    expect(window.innerWidth).toBeLessThan(1280);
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
    take.restore();
    getIssue.mockRestore();
    getInbox.mockRestore();
  }
});
