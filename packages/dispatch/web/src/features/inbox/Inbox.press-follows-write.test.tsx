/**
 * The Inbox's rule for whose doing a row's going is (`readerTook` in `Inbox.tsx`) under the press
 * that follows its write (`features/writes/write-store.ts`'s `pressFollowsWrite`): a write of the
 * reader's own that takes a row and may have been made - stopped, with no verdict of Dispatch's -
 * takes that row while its press is still the reader's (`pressStillReaders`), so the later read
 * that draws the write, and takes the row away, hands the focus on as the write's landing does.
 * And a question back's press stays the reader's through the read its landing starts, which takes
 * the row. The landing rows of each write are `Inbox.test.tsx`'s.
 */
import { beforeAll, expect, spyOn, test } from "bun:test";
// biome-ignore lint/style/noRestrictedImports: the Priority row keeps the row hold's bare pointerover and its pointerout with a relatedTarget, which user-event has no form for.
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { pickNamed } from "../../__tests__/list-picks";
import { keptBeforeReload, reloadWith } from "../../__tests__/reloaded-write";
import {
  answerAskAnswers,
  answerAskDeclines,
  answerAskHandOns,
  answerAskSnoozes,
  answerIssueComments,
  answerIssuePatches,
} from "../../__tests__/send-answers";
import { ApiError, answerAskRequest, api } from "../../api/client";
import type { Ask, AskSnooze, Comment, InboxRow, Issue } from "../../api/types";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SendStoppedError } from "../writes/keyed-write";
import { answerAskInput } from "./answer-ask";
import { installInboxApiMocks, issueAsk, mockAskReads } from "./inbox-fixture";
import {
  address,
  inboxIssue,
  mockIssueReads,
  narrowIssueOf,
  renderInbox,
  rowIds,
  selectedIds,
  setInboxViewport,
  shortRow,
  soon,
  widenToReadingPane,
} from "./inbox-page-fixture";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, so the file
// loads the engine before its first row.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();

/** What holds the focus, as the rows name it: a list row by its id, else an element by its test
 *  id, else by its tag (`BODY`). */
function focusedTarget(): string | null {
  const focused = document.activeElement;
  if (focused === null) return null;
  const row = focused.getAttribute("data-inbox-row");
  if (row !== null) return `${row} row`;
  return focused.getAttribute("data-testid") ?? focused.tagName;
}

/** Ends `attempt`, a write's attempt that answers only as the row ends it, with no verdict of
 *  Dispatch's: the write may have been made. */
async function stopped(attempt: {
  readonly promise: Promise<unknown>;
  readonly reject: (reason: unknown) => void;
}): Promise<void> {
  attempt.reject(new SendStoppedError());
  await attempt.promise.catch(() => undefined);
}

/** The comment a question back of `askId` on `issueKey` lands as. */
function postedComment(issueKey: string, askId: string, body: string): Comment {
  return {
    anchor: null,
    ask_id: askId,
    author: { id: "alice", kind: "user" },
    body,
    created_at: "2026-09-11T02:00:00Z",
    edited_at: null,
    id: `${askId}-comment`,
    issue_key: issueKey,
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: "agent",
    ...commentDeliveryFields(),
  };
}

/** Opens the menu of the card in `pane` from More actions with the keyboard, and presses `item`
 *  in it. */
async function menuItemFromKeys(user: UserEvent, pane: HTMLElement, item: string): Promise<void> {
  const more = within(pane).getByRole("button", { name: "More actions" });
  act(() => more.focus());
  await user.keyboard("{Enter}");
  const action = await screen.findByRole("menuitem", { name: item });
  act(() => action.focus());
  await user.keyboard("{Enter}");
}

/** Puts `words` in the answer box of the card in `pane`. */
async function writeAnswer(user: UserEvent, pane: HTMLElement, words: string): Promise<void> {
  await user.click(within(pane).getByLabelText("Your answer"));
  await user.paste(words);
}

/** A write of the reader's own from X's reading column that takes X, `ask-a`, out of their Inbox
 *  once it is made, and which the case ends with no verdict of Dispatch's. */
type MayTakeKind =
  | "Assign to me"
  | "Retry of a refused Assign to me"
  | "hand-on from the card's menu"
  | "decline"
  | "Snooze"
  | "Answer";

/** A question back of the reader's own from X's reading column, which takes X once it is made,
 *  and whose words stay in X's answer box while the case ends it with no verdict of Dispatch's. */
type KeptForWordsKind =
  | "question back"
  | "question back from the card's `b`"
  | "Retry of a refused question back";

/** One `MayTakeKind` or `KeptForWordsKind` on X, listed above the other row Y, `ask-b`. */
interface MayTake {
  /** What Dispatch lists at first: X, then Y. */
  readonly asks: readonly InboxRow[];
  /** What Dispatch lists once it made the write, which leaves Y alone among the drawn rows. */
  readonly after: () => readonly InboxRow[];
  /** Where the Inbox opens: an Assign to me is drawn only for a row nobody holds. */
  readonly route: string;
  /** The reader's press in X's column, from the keyboard, until its write is out. */
  readonly press: (user: UserEvent, pane: HTMLElement) => Promise<void>;
  /** The write ends with no verdict of Dispatch's. */
  readonly stop: () => Promise<void>;
  readonly restore: () => void;
}

const MAY_TAKES: Record<MayTakeKind, () => MayTake> = {
  "Assign to me": () => {
    const x = issueAsk(
      {
        id: "ask-a",
        issue: { assignee: null, key: "CORE-1", title: "Nobody's issue" },
        question: "Which approach?",
      },
      null
    );
    const y = issueAsk(
      {
        id: "ask-b",
        issue: { assignee: null, key: "CORE-2", title: "Nobody's other issue" },
        issue_key: "CORE-2",
        question: "Which format?",
      },
      null
    );
    const save = Promise.withResolvers<Issue>();
    const patchIssue = answerIssuePatches().mockReturnValue(save.promise);
    const getAsk = mockAskReads([x, y]);
    return {
      after: () => [
        {
          ...x,
          issue: { assignee: "alice", key: "CORE-1", title: "Nobody's issue" },
          waiting_on_person: "alice",
        },
        y,
      ],
      asks: [x, y],
      press: async (user, pane) => {
        const assign = within(pane).getByRole("button", { name: "Assign CORE-1 to me" });
        act(() => assign.focus());
        await user.keyboard("{Enter}");
        await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
      },
      restore: () => {
        save.resolve(narrowIssueOf(x, "alice"));
        getAsk.mockRestore();
        patchIssue.mockRestore();
      },
      route: "/?assignee=unassigned",
      stop: () => stopped(save),
    };
  },
  "Retry of a refused Assign to me": () => {
    const x = issueAsk(
      {
        id: "ask-a",
        issue: { assignee: null, key: "CORE-1", title: "Nobody's issue" },
        question: "Which approach?",
      },
      null
    );
    const y = issueAsk(
      {
        id: "ask-b",
        issue: { assignee: null, key: "CORE-2", title: "Nobody's other issue" },
        issue_key: "CORE-2",
        question: "Which format?",
      },
      null
    );
    const retried = Promise.withResolvers<Issue>();
    const patchIssue = answerIssuePatches()
      .mockImplementationOnce(() =>
        Promise.reject(new ApiError(409, { code: "ISSUE_CLOSED", error: "CORE-1 is closed" }))
      )
      .mockImplementationOnce(() => retried.promise);
    const getAsk = mockAskReads([x, y]);
    return {
      after: () => [
        {
          ...x,
          issue: { assignee: "alice", key: "CORE-1", title: "Nobody's issue" },
          waiting_on_person: "alice",
        },
        y,
      ],
      asks: [x, y],
      press: async (user, pane) => {
        await user.click(within(pane).getByRole("button", { name: "Assign CORE-1 to me" }));
        const refused = await within(pane).findByRole("alert");
        const retry = within(refused).getByRole("button", { name: "Retry" });
        act(() => retry.focus());
        await user.keyboard("{Enter}");
        await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2));
      },
      restore: () => {
        retried.resolve(narrowIssueOf(x, "alice"));
        getAsk.mockRestore();
        patchIssue.mockRestore();
      },
      route: "/?assignee=unassigned",
      stop: () => stopped(retried),
    };
  },
  "hand-on from the card's menu": () => {
    const x = inboxIssue("ask-a", "CORE-1", "Which approach?", {
      asked_of: "alice",
      issue: { assignee: "bob", key: "CORE-1", title: "Bob's issue" },
    });
    const y = inboxIssue("ask-b", "CORE-2", "Which format?");
    const handOn = Promise.withResolvers<Ask>();
    const handAskTo = answerAskHandOns().mockReturnValue(handOn.promise);
    const people = spyOn(api, "listUsers").mockResolvedValue([
      { login: "alice" },
      { login: "bob" },
    ]);
    const getAsk = mockAskReads([x, y]);
    return {
      after: () => [{ ...x, asked_of: null, waiting_on_person: "bob" }, y],
      asks: [x, y],
      press: async (user, pane) => {
        await menuItemFromKeys(user, pane, "Hand this question to…");
        const picker = await screen.findByRole("dialog", { name: "Hand this question to" });
        const bob = await within(picker).findByRole("button", { name: /^bob\b/ });
        act(() => bob.focus());
        await user.keyboard("{Enter}");
        await waitFor(() => expect(handAskTo).toHaveBeenCalledTimes(1));
      },
      restore: () => {
        getAsk.mockRestore();
        people.mockRestore();
        handAskTo.mockRestore();
      },
      route: "/",
      stop: () => stopped(handOn),
    };
  },
  decline: () => {
    const x = inboxIssue("ask-a", "CORE-1", "Which approach?");
    const y = inboxIssue("ask-b", "CORE-2", "Which format?");
    const sent = Promise.withResolvers<Ask>();
    const declineAsk = answerAskDeclines().mockReturnValue(sent.promise);
    const getAsk = mockAskReads([x, y]);
    return {
      after: () => [y],
      asks: [x, y],
      press: async (user, pane) => {
        await menuItemFromKeys(user, pane, "Decline to answer");
        const dialog = await screen.findByRole("dialog", { name: "Decline to answer" });
        const confirm = within(dialog).getByRole("button", { name: "Decline to answer" });
        act(() => confirm.focus());
        await user.keyboard("{Enter}");
        await waitFor(() => expect(declineAsk).toHaveBeenCalledTimes(1));
      },
      restore: () => {
        getAsk.mockRestore();
        declineAsk.mockRestore();
      },
      route: "/",
      stop: () => stopped(sent),
    };
  },
  Snooze: () => {
    const x = inboxIssue("ask-a", "CORE-1", "Which approach?");
    const y = inboxIssue("ask-b", "CORE-2", "Which format?");
    // Snoozed is folded, so the row the Snooze moves there is drawn no more.
    const later = inboxIssue("ask-later", "CORE-3", "Already snoozed", { snoozed_until: soon() });
    const saved = Promise.withResolvers<AskSnooze>();
    let until = "";
    const snoozeAsk = answerAskSnoozes().mockImplementation((_id, { snoozed_until }) => {
      until = snoozed_until;
      return saved.promise;
    });
    const getAsk = mockAskReads([x, y, later]);
    return {
      after: () => [{ ...x, snoozed_until: until }, y, later],
      asks: [x, y, later],
      press: async (user, pane) => {
        const picker = within(pane).getByLabelText("Snooze CORE-1: Which approach?");
        act(() => picker.focus());
        await user.keyboard("{Enter}");
        await user.keyboard("tom");
        await user.keyboard("{Enter}");
        await waitFor(() => expect(snoozeAsk).toHaveBeenCalledTimes(1));
      },
      restore: () => {
        getAsk.mockRestore();
        snoozeAsk.mockRestore();
      },
      route: "/",
      stop: () => stopped(saved),
    };
  },
  // An option picked and no words written: words in the box would keep the question in the
  // column (`KEPT_FOR_WORDS` below).
  Answer: () => {
    const x = inboxIssue("ask-a", "CORE-1", "Which approach?", {
      options: [{ label: "Ship" }, { label: "Hold" }],
    });
    const y = inboxIssue("ask-b", "CORE-2", "Which format?");
    const sent = Promise.withResolvers<Ask>();
    const answerAsk = answerAskAnswers().mockReturnValue(sent.promise);
    const getAsk = mockAskReads([x, y]);
    return {
      after: () => [y],
      asks: [x, y],
      press: async (user, pane) => {
        await user.click(await within(pane).findByRole("radio", { name: /^Ship/ }));
        const answer = within(pane).getByRole("button", { name: "Answer" });
        act(() => answer.focus());
        await user.keyboard("{Enter}");
        await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
      },
      restore: () => {
        getAsk.mockRestore();
        answerAsk.mockRestore();
      },
      route: "/",
      stop: () => stopped(sent),
    };
  },
};

const KEPT_FOR_WORDS: Record<KeptForWordsKind, () => MayTake> = {
  "question back": () => {
    const x = inboxIssue("ask-a", "CORE-1", "Which approach?");
    const y = inboxIssue("ask-b", "CORE-2", "Which format?");
    const sent = Promise.withResolvers<Comment>();
    const createComment = answerIssueComments().mockReturnValue(sent.promise);
    const getAsk = mockAskReads([x, y]);
    return {
      after: () => [y],
      asks: [x, y],
      press: async (user, pane) => {
        await writeAnswer(user, pane, "Ship what, exactly?");
        await user.click(within(pane).getByRole("button", { name: "Answer" }));
        const askBack = await within(pane).findByRole("button", { name: "Ask back instead" });
        act(() => askBack.focus());
        await user.keyboard("{Enter}");
        await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
      },
      restore: () => {
        getAsk.mockRestore();
        createComment.mockRestore();
      },
      route: "/",
      stop: () => stopped(sent),
    };
  },
  "question back from the card's `b`": () => {
    const x = inboxIssue("ask-a", "CORE-1", "Which approach?");
    const y = inboxIssue("ask-b", "CORE-2", "Which format?");
    const sent = Promise.withResolvers<Comment>();
    const createComment = answerIssueComments().mockReturnValue(sent.promise);
    const getAsk = mockAskReads([x, y]);
    return {
      after: () => [y],
      asks: [x, y],
      press: async (user, pane) => {
        await writeAnswer(user, pane, "Can we wait for the freeze?");
        const answer = within(pane).getByRole("button", { name: "Answer" });
        act(() => answer.focus());
        await user.keyboard("b");
        await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
      },
      restore: () => {
        getAsk.mockRestore();
        createComment.mockRestore();
      },
      route: "/",
      stop: () => stopped(sent),
    };
  },
  "Retry of a refused question back": () => {
    const x = inboxIssue("ask-a", "CORE-1", "Which approach?");
    const y = inboxIssue("ask-b", "CORE-2", "Which format?");
    const retried = Promise.withResolvers<Comment>();
    const createComment = answerIssueComments()
      .mockImplementationOnce(() =>
        Promise.reject(new ApiError(400, { error: "Dispatch refused this comment." }))
      )
      .mockImplementationOnce(() => retried.promise);
    const getAsk = mockAskReads([x, y]);
    return {
      after: () => [y],
      asks: [x, y],
      press: async (user, pane) => {
        await writeAnswer(user, pane, "Ship what, exactly?");
        await user.click(within(pane).getByRole("button", { name: "Answer" }));
        await user.click(await within(pane).findByRole("button", { name: "Ask back instead" }));
        const refused = await within(pane).findByRole("alert");
        const retry = within(refused).getByRole("button", { name: "Retry" });
        act(() => retry.focus());
        await user.keyboard("{Enter}");
        await waitFor(() => expect(createComment).toHaveBeenCalledTimes(2));
      },
      restore: () => {
        getAsk.mockRestore();
        createComment.mockRestore();
      },
      route: "/",
      stop: () => stopped(retried),
    };
  },
};

/** Opens the Inbox beside its reading column for `take`, makes its press in X's column, ends its
 *  write with no verdict of Dispatch's, which leaves X listed, and then has a later read draw the
 *  write made, which leaves Y alone among the drawn rows. `check` is handed the control the press
 *  left the focus on as the write ended. */
async function mayHaveBeenMade(
  take: MayTake,
  check: (pressed: Element | null) => void
): Promise<void> {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  let served = take.asks;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => [...served]);
  const getIssue = mockIssueReads();
  const stopFixup = emulateChromiumFocusFixup();
  const { queryClient, unmount } = renderInbox(take.route, { main: true });
  const readsSettled = () => expect(queryClient.isFetching({ queryKey: ["inbox"] })).toBe(0);
  try {
    const pane = await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    await take.press(user, pane);
    await afterFrameAndTasks();
    await act(take.stop);
    await waitFor(readsSettled);
    await afterFrameAndTasks();
    expect(rowIds()).toContain("ask-a");
    const pressed = document.activeElement;
    expect(pressed).not.toBe(document.body);

    served = take.after();
    await act(async () => {
      await queryClient.invalidateQueries({ queryKey: ["inbox"] });
    });
    await waitFor(() => expect(rowIds()).toEqual(["ask-b"]));
    await waitFor(readsSettled);
    await afterFrameAndTasks();
    check(pressed);
  } finally {
    unmount();
    stopFixup();
    narrow();
    take.restore();
    getIssue.mockRestore();
    getInbox.mockRestore();
  }
}

// The reader's own write from X's reading column ends with no verdict of Dispatch's, so it may
// have been made, and X stays listed. A later read then draws it made and takes X out of the
// reader's Inbox while the write's press is still theirs: that loss is the reader's, as the
// write's landing would be, so the focus their press left in the column goes to the column's stop
// of the question the selection moves to, never to the body.
test.each(Object.keys(MAY_TAKES) as MayTakeKind[])(
  "the reader's own %s from the reading column that may have been made hands the focus on when a later read takes its row",
  async (kind) => {
    await mayHaveBeenMade(MAY_TAKES[kind](), () => {
      expect({
        focused: focusedTarget(),
        selected: selectedIds(),
      }).toEqual({ focused: "inbox-pane-scroller", selected: ["ask-b"] });
    });
  }
);

// Guard: a question back that may have been made leaves its words in X's
// answer box, and the column keeps a question whose box holds the reader's words when its row
// leaves (`pane-selection.ts`'s `paneRow`), so the later read takes X off the list but not out of
// the column, and the focus stays on the control the press left it on.
test.each(Object.keys(KEPT_FOR_WORDS) as KeptForWordsKind[])(
  "guard: the reader's own %s from the reading column that may have been made keeps its question in the column for its words when a later read takes its row, and the focus where it was",
  async (kind) => {
    await mayHaveBeenMade(KEPT_FOR_WORDS[kind](), (pressed) => {
      expect(within(screen.getByTestId("inbox-pane")).getByText("Which approach?")).toBeTruthy();
      expect(document.activeElement).toBe(pressed);
    });
  }
);

// The same for a Priority pick, the last row's, with the pointer resting on it under
// `?priority=P1`: the pick ends with no verdict, which puts P1 back, and a later read draws it
// made, at P2, out of the filter. The pointer keeps the row; once it leaves, the row goes, and with
// no row left the focus the pick left on the column's Priority goes to the list's own stop
// (`focusEmptyList`), as after any loss the reader's own act caused, never to the body.
test("a Priority pick that may have been made takes its row, so the last row a later read moves out of the filter hands the focus to the list's own stop once the pointer leaves it", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const first = inboxIssue("ask-a", "CORE-1", "Which approach?", { priority: 1 });
  const second = inboxIssue("ask-b", "CORE-2", "Which format?", { priority: 2 });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([first, second]);
  const getAsk = mockAskReads([first, second]);
  const getIssue = mockIssueReads();
  const save = Promise.withResolvers<Issue>();
  const patch = answerIssuePatches().mockReturnValue(save.promise);
  const stopFixup = emulateChromiumFocusFixup();
  const { queryClient, unmount } = renderInbox("/?priority=P1");
  try {
    const pane = await screen.findByTestId("inbox-pane");
    // user-event's hover sends a fixed mouse sequence; the row's hold reads this pointerover alone.
    fireEvent.pointerOver(shortRow("ask-a"));
    const priority = within(pane).getByRole("button", { name: pickNamed("Priority of CORE-1") });
    act(() => priority.focus());
    await user.keyboard("{Enter}");
    await user.keyboard("P2");
    await user.keyboard("{Enter}");
    await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
    await afterFrameAndTasks();
    await act(() => stopped(save));
    await afterFrameAndTasks();
    getInbox.mockResolvedValue([{ ...first, priority: 2 }, second]);
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    await afterFrameAndTasks();
    expect(rowIds(), "the pointer keeps the row").toEqual(["ask-a"]);
    expect(priority).toHaveFocus();

    // user-event's unhover can set no relatedTarget, which is what the row's release reads.
    const held = shortRow("ask-a");
    fireEvent.pointerOut(held, { relatedTarget: document.body });
    fireEvent.pointerLeave(held);
    await afterFrameAndTasks();
    expect({
      column: screen.queryByTestId("inbox-pane"),
      focused: focusedTarget(),
      rows: rowIds(),
    }).toEqual({ column: null, focused: "inbox-list", rows: [] });
  } finally {
    unmount();
    stopFixup();
    narrow();
    patch.mockRestore();
    getIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

// A question back that lands hands the turn to the asker, and the read of the Inbox its landing
// starts takes the row away. The question back's press stays the reader's until that read
// answers, though the write itself has settled, so the row's going is still the press's, and the
// focus goes to the column's stop of the question the selection moves to, however long the read
// takes.
test("a question back that lands keeps its press through the read it starts, so that read's removal of its row hands the focus on", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const x = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const y = inboxIssue("ask-b", "CORE-2", "Which format?");
  const sent = Promise.withResolvers<Comment>();
  const createComment = answerIssueComments().mockReturnValue(sent.promise);
  const getAsk = mockAskReads([x, y]);
  const reread = Promise.withResolvers<InboxRow[]>();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([x, y]);
  const getIssue = mockIssueReads();
  const stopFixup = emulateChromiumFocusFixup();
  const { unmount } = renderInbox("/", { main: true });
  try {
    const pane = await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    await writeAnswer(user, pane, "Can we wait for the freeze?");
    const answer = within(pane).getByRole("button", { name: "Answer" });
    act(() => answer.focus());
    await user.keyboard("b");
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    await afterFrameAndTasks();
    getInbox.mockReturnValue(reread.promise);
    await act(async () => {
      sent.resolve(postedComment("CORE-1", "ask-a", "Can we wait for the freeze?"));
      await sent.promise;
    });
    await afterFrameAndTasks();
    expect(rowIds()).toContain("ask-a");
    expect(document.activeElement).not.toBe(document.body);

    await act(async () => reread.resolve([y]));
    await waitFor(() => expect(rowIds()).toEqual(["ask-b"]));
    await afterFrameAndTasks();
    expect({
      focused: focusedTarget(),
      selected: selectedIds(),
    }).toEqual({ focused: "inbox-pane-scroller", selected: ["ask-b"] });
  } finally {
    await act(async () => reread.resolve([y]));
    unmount();
    stopFixup();
    narrow();
    getIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    createComment.mockRestore();
  }
});

// A reload kept the reader's answer with no verdict of Dispatch's, and its card in the drawer says
// so with its Retry. Retry pressed from the keyboard sends the answer again: the note stays drawn,
// its Retry held while the write is out, so the focus stays on it rather than going to the body.
test("a kept answer's Retry pressed from the keyboard in the drawer keeps the focus on itself, held, while the answer is out again", async () => {
  const user = userEvent.setup();
  const x = inboxIssue("ask-a", "CORE-1", "Which approach?", {
    options: [{ label: "Ship" }, { label: "Hold" }],
  });
  const y = inboxIssue("ask-b", "CORE-2", "Which format?");
  const getAsk = mockAskReads([x, y]);
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([x, y]);
  const getIssue = mockIssueReads();
  const answerAsk = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
  const { key, kept } = await keptBeforeReload({
    label: "Answer to “Which approach?”",
    request: answerAskRequest(x.id, answerAskInput(x, ["Ship"], "")),
    subject: `answer:${x.id}`,
  });
  const { client, writes } = reloadWith(key, kept);
  const stopFixup = emulateChromiumFocusFixup();
  const { unmount } = renderInbox("/", { client, pane: false });
  try {
    const card = await screen.findByTestId("ask-ask-a");
    const note = await within(card).findByText(/Dispatch has not confirmed your answer/);
    const retry = within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" });
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(2));
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(retry);
    expect(retry).toHaveAttribute("aria-disabled", "true");
  } finally {
    act(() => writes.clear());
    unmount();
    stopFixup();
    answerAsk.mockRestore();
    getIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

// Guard: below 1280 px the reader's own question back lands, and then they press elsewhere in the
// reading view before the read that drops its row answers. That later press ends the question
// back's press, so the row's going is no act of theirs: the list comes back saying the row left,
// and nothing hands the focus on from where their own press left it.
test("guard: a reader who moved on after their own question back landed is not moved when the read after it drops the row: the list comes back saying the row left", async () => {
  const user = userEvent.setup();
  const x = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const y = inboxIssue("ask-b", "CORE-2", "Which format?");
  const sent = Promise.withResolvers<Comment>();
  const createComment = answerIssueComments().mockReturnValue(sent.promise);
  const getAsk = mockAskReads([x, y]);
  const reread = Promise.withResolvers<InboxRow[]>();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([x, y]);
  const getIssue = mockIssueReads();
  const stopFixup = emulateChromiumFocusFixup();
  const { unmount } = renderInbox("/", { main: true });
  try {
    expect(window.innerWidth).toBeLessThan(1280);
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    await user.click(shortRow("ask-a"));
    await waitFor(() => expect(address()).toBe("/?item=ask-a"));
    const pane = await within(screen.getByTestId("inbox-reading-view")).findByTestId("inbox-pane");
    await writeAnswer(user, pane, "Ship what, exactly?");
    await user.click(within(pane).getByRole("button", { name: "Answer" }));
    const askBack = await within(pane).findByRole("button", { name: "Ask back instead" });
    act(() => askBack.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    await afterFrameAndTasks();
    getInbox.mockReturnValue(reread.promise);
    await act(async () => {
      sent.resolve(postedComment("CORE-1", "ask-a", "Ship what, exactly?"));
      await sent.promise;
    });
    await afterFrameAndTasks();
    await user.click(screen.getByTestId("inbox-pane-scroller"));
    await afterFrameAndTasks();
    expect(rowIds()).toContain("ask-a");

    await act(async () => reread.resolve([y]));
    await waitFor(() => expect(rowIds()).toEqual(["ask-b"]));
    await afterFrameAndTasks();
    expect({
      address: address(),
      focused: focusedTarget(),
      left: screen.queryByText("This item left your Inbox.") !== null,
    }).toEqual({ address: "/", focused: "BODY", left: true });
  } finally {
    await act(async () => reread.resolve([y]));
    unmount();
    stopFixup();
    getIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    createComment.mockRestore();
  }
});

// Below 1280 px the bar's Snooze of the row open in the reading view ends with no verdict of
// Dispatch's, so the row stays, and a later read draws the snooze made and takes the row while
// the pick's press is still the reader's: their own act, so the view moves on to the next row
// rather than bringing the list back to say the row left.
test("below the column's width, the bar's Snooze of the open row that may have been made hands the reading view on to the next row when a later read takes it", async () => {
  const user = userEvent.setup();
  const restoreWidth = setInboxViewport({ width: 1024 });
  const x = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const y = inboxIssue("ask-b", "CORE-2", "Which format?");
  // Snoozed is folded, so the row the Snooze moves there is drawn no more.
  const later = inboxIssue("ask-later", "CORE-3", "Already snoozed", { snoozed_until: soon() });
  let served = [x, y, later];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => [...served]);
  const getAsk = mockAskReads([x, y, later]);
  const getIssue = mockIssueReads();
  const saved = Promise.withResolvers<AskSnooze>();
  let until = "";
  const snoozeAsk = answerAskSnoozes().mockImplementation((_id, { snoozed_until }) => {
    until = snoozed_until;
    return saved.promise;
  });
  const { queryClient, unmount } = renderInbox("/", { main: true });
  const readsSettled = () => expect(queryClient.isFetching({ queryKey: ["inbox"] })).toBe(0);
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    await user.click(shortRow("ask-a"));
    await waitFor(() => expect(address()).toBe("/?item=ask-a"));
    const view = screen.getByTestId("inbox-reading-view");
    await user.click(within(view).getByTestId("inbox-pane-scroller"));
    await user.keyboard("x");
    await screen.findByText("1 selected");
    const picker = screen.getByLabelText("Snooze selected asks");
    act(() => picker.focus());
    await user.keyboard("{Enter}");
    await user.keyboard("tom");
    await user.keyboard("{Enter}");
    await waitFor(() => expect(snoozeAsk).toHaveBeenCalledTimes(1));
    await afterFrameAndTasks();
    await act(() => stopped(saved));
    await waitFor(readsSettled);
    await afterFrameAndTasks();
    expect(address()).toBe("/?item=ask-a");

    served = [{ ...x, snoozed_until: until }, y, later];
    await act(async () => {
      await queryClient.invalidateQueries({ queryKey: ["inbox"] });
    });
    await waitFor(readsSettled);
    await afterFrameAndTasks();
    expect({
      address: address(),
      left: screen.queryByText("This item left your Inbox.") !== null,
    }).toEqual({ address: "/?item=ask-b", left: false });
  } finally {
    unmount();
    restoreWidth();
    snoozeAsk.mockRestore();
    getIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

// Below 1280 px the reader changes the recorded answer of an answered question's own row in the
// reading view, and a live read takes the row out of the Inbox while the Save is out: the view
// keeps the row for the change. A change of a recorded answer takes no row (`takesRow`), so the
// Save that lands then ends the change under a press made before the keep began, and the row
// left by that other read: the list comes back saying the row left, rather than the view moving
// on to the next row.
test("guard: below the column's width, a changed answer's Save that lands after a live read took its row brings the list back saying the row left", async () => {
  const user = userEvent.setup();
  const restoreWidth = setInboxViewport({ width: 1024 });
  const answer = { at: "2026-09-11T03:00:00Z", selected: [], text: "Ship it.", user: "alice" };
  const x = issueAsk({
    answer,
    id: "ask-done",
    issue: { assignee: "alice", key: "CORE-3", title: "CORE-3 title" },
    issue_key: "CORE-3",
    question: "Which approach?",
    state: "answered",
  });
  const y = inboxIssue("ask-b", "CORE-2", "Which format?");
  let served = [x, y];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => [...served]);
  const getAsk = mockAskReads([x, y]);
  const getIssue = mockIssueReads();
  const saved = Promise.withResolvers<Ask>();
  const answerAsk = answerAskAnswers().mockReturnValue(saved.promise);
  const { queryClient, unmount } = renderInbox("/?item=ask-done", { main: true });
  const readsSettled = () => expect(queryClient.isFetching({ queryKey: ["inbox"] })).toBe(0);
  try {
    const view = await screen.findByTestId("inbox-reading-view");
    await user.click(await within(view).findByRole("button", { name: "Change answer" }));
    const box = await within(view).findByLabelText("Your answer");
    await user.click(box);
    await user.keyboard("{End} Hold the rest.");
    const save = within(view).getByRole("button", { name: "Save answer" });
    act(() => save.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));

    served = [y];
    await act(async () => {
      await queryClient.invalidateQueries({ queryKey: ["inbox"] });
    });
    await waitFor(readsSettled);
    await afterFrameAndTasks();
    expect(address()).toBe("/?item=ask-done");

    await act(async () => {
      saved.resolve({ ...x, answer: { ...answer, text: "Ship it. Hold the rest." } });
      await saved.promise;
    });
    await waitFor(() => expect(address()).not.toBe("/?item=ask-done"));
    await afterFrameAndTasks();
    expect({
      address: address(),
      left: screen.queryByText("This item left your Inbox.") !== null,
    }).toEqual({ address: "/", left: true });
  } finally {
    unmount();
    restoreWidth();
    answerAsk.mockRestore();
    getIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

// A reload kept the reader's answer with no verdict of Dispatch's, and its card in the drawer says
// so with its Retry. Retry pressed from the keyboard lands: the note goes, and the focus with it
// to the card. The read of the Inbox the landing starts then leaves the row out, and the reader's
// hand keeps the card the focus is in: the page says the row left, and the focus stays on the
// card, with no press of theirs held through that read.
test("a kept answer's Retry pressed from the keyboard in the drawer lands with the focus on its card, which the reader's hand keeps when the read after the landing takes the row", async () => {
  const user = userEvent.setup();
  const x = inboxIssue("ask-a", "CORE-1", "Which approach?", {
    options: [{ label: "Ship" }, { label: "Hold" }],
  });
  const y = inboxIssue("ask-b", "CORE-2", "Which format?");
  const getAsk = mockAskReads([x, y]);
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([x, y]);
  const getIssue = mockIssueReads();
  const answerAsk = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
  const { key, kept } = await keptBeforeReload({
    label: "Answer to “Which approach?”",
    request: answerAskRequest(x.id, answerAskInput(x, ["Ship"], "")),
    subject: `answer:${x.id}`,
  });
  const { client, writes } = reloadWith(key, kept);
  const retried = Promise.withResolvers<Ask>();
  answerAsk.mockImplementation(() => retried.promise);
  const reread = Promise.withResolvers<InboxRow[]>();
  const stopFixup = emulateChromiumFocusFixup();
  const { unmount } = renderInbox("/", { client, pane: false });
  try {
    const card = await screen.findByTestId("ask-ask-a");
    const note = await within(card).findByText(/Dispatch has not confirmed your answer/);
    const retry = within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" });
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(2));
    await afterFrameAndTasks();
    getInbox.mockReturnValue(reread.promise);
    const readsBefore = getInbox.mock.calls.length;
    await act(async () => {
      retried.resolve({
        ...x,
        answer: { at: "2026-09-11T03:00:00Z", selected: ["Ship"], text: null, user: "alice" },
        state: "answered",
      });
      await retried.promise;
    });
    await afterFrameAndTasks();
    expect(getInbox.mock.calls.length).toBeGreaterThan(readsBefore);
    const landed = focusedTarget();
    await act(async () => {
      reread.resolve([y]);
      await reread.promise;
    });
    await waitFor(() => expect(client.isFetching({ queryKey: ["inbox"] })).toBe(0));
    await afterFrameAndTasks();
    expect({
      focused: focusedTarget(),
      landed,
      left: screen.queryByText("This item left your Inbox.") !== null,
      rows: rowIds(),
    }).toEqual({ focused: "ask-a row", landed: "ask-a row", left: true, rows: ["ask-a", "ask-b"] });
  } finally {
    act(() => writes.clear());
    unmount();
    stopFixup();
    answerAsk.mockRestore();
    getIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});
