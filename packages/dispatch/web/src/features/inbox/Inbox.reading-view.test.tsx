/**
 * The Inbox page below the reading column's width (INFRA-5200): short rows, and the one row the
 * reader opens read in place of the list (`ReadingView`), with its way back through the Inbox
 * control, the browser's Back and Escape, and what answering, snoozing, assigning, marking and
 * the server's own moves do to it. Each row stays at happy-dom's own 1024 px, or says where it
 * moves the window (`movableReadingPaneWidth`). The column beside the list is `Inbox.test.tsx`'s.
 */
import { afterEach, beforeAll, describe, expect, type Mock, spyOn, test } from "bun:test";
import type { QueryClient } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: this file keeps the motion hold's bare pointermove over the hidden list and its pointerleave, which user-event has no form for: its hover sends a fixed mouse sequence to a row, which the list's hand would hold.
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";

import { disarm } from "../../__tests__/armed-press";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { jump, onFakeClock } from "../../__tests__/fake-clock";
import { elementPaint, elementTimingObserver, spyOnRum } from "../../__tests__/first-screen-timing";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { pickIn } from "../../__tests__/issue-picks";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { type FocusMove, watchMoves } from "../../__tests__/laid-out-rows";
import { type WatchedScroll, watchScrolls } from "../../__tests__/scroll-box";
import {
  answerAskAnswers,
  answerAskSnoozes,
  answerInboxDismisses,
  answerIssuePatches,
} from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import { inboxQuery, myRepliesKey } from "../../api/queries";
import type { Comment, InboxRow, Issue, MyRepliesResponse, MyReplyRow } from "../../api/types";
import { armHandOff, holdHandOff, pressMadeIn } from "../../components/focus-place";
import { firstVisibleTarget } from "../../lib/browser-timing-draws";
import type * as BrowserTimings from "../../lib/browser-timings";
import * as browserTimings from "../../lib/browser-timings";
import { FIRST_SCREEN_TARGETS } from "../../lib/browser-timings";
import type { rumMark } from "../../lib/rum";
import { PRESS_LIMIT_MS, TIMING_MARK } from "../../lib/timing-contract";
import { focusVisibleRing } from "../../theme/shell-classes";
import { moveTheBox, putTheBoxAt } from "../doc/readers-place";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { formTree, withoutFormComments } from "../refs/task-form-drawing-fixture";
import { appKeymap } from "../shell/keymap";
import { plannerAgentRow, replyRow } from "../threads/replies-fixture";
import {
  installInboxApiMocks,
  issueAsk,
  mockAskReads,
  mockCommentThreadReads,
  secretRequest,
  selectWords,
} from "./inbox-fixture";
import {
  address,
  headings,
  holdThreadsRead,
  inboxIssue,
  mockIssueReads,
  movableReadingPaneWidth,
  narrowIssueOf,
  renderInbox,
  rowIds,
  selectedIds,
  shortRow,
  soon,
} from "./inbox-page-fixture";
import { holdSection } from "./pane-placement";
import * as controlNames from "./useControlName";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

const mocks = installInboxApiMocks();

test.each(["page", "drawer"])(
  "the Inbox %s only renders the ask a refetch changes and reorders",
  async (layout) => {
    const [first, second, moved] = [
      inboxIssue("first", "CORE-1", "First question", { created_at: soon(-1) }),
      inboxIssue("second", "CORE-2", "Second question", { created_at: soon(-2) }),
      inboxIssue("moved", "CORE-3", "Original question", { created_at: soon(-3) }),
    ] as const;
    const initial = [first, second, moved];
    const changed = { ...moved, question: "Updated question", created_at: soon(-0.5) };
    const getInbox = spyOn(api, "getInbox")
      .mockResolvedValueOnce(initial)
      .mockResolvedValue(structuredClone([changed, first, second]));
    const getAsk = mockAskReads(initial);
    const getIssue = mockIssueReads();
    // Both actual row components call this hook while rendering their control names. The fixture
    // leaves the reading pane closed, so there is no second control on the same ask to count.
    const presentation = spyOn(controlNames, "useControlName");
    const { queryClient, unmount } = renderInbox("/?group=none", { pane: layout === "page" });
    try {
      await waitFor(() => expect(rowIds()).toEqual(["first", "second", "moved"]));
      await afterFrameAndTasks();
      expect(new Set(presentation.mock.calls.map(([ask]) => ask.id))).toEqual(
        new Set(["first", "second", "moved"])
      );
      presentation.mockClear();
      await act(async () =>
        queryClient.refetchQueries({ exact: true, queryKey: inboxQuery().queryKey })
      );
      await waitFor(() => expect(rowIds()).toEqual(["moved", "first", "second"]));
      await afterFrameAndTasks();
      expect(shortRow("moved")).toHaveTextContent("Updated question");
      expect(new Set(presentation.mock.calls.map(([ask]) => ask.id))).toEqual(new Set(["moved"]));
    } finally {
      unmount();
      presentation.mockRestore();
      getInbox.mockRestore();
      getAsk.mockRestore();
      getIssue.mockRestore();
    }
  }
);

test("a drawer card held through a newer Inbox read seeds its thread at the older snapshot time", async () => {
  const old = inboxIssue("held", "CORE-1", "Older question");
  const getInbox = spyOn(api, "getInbox")
    .mockResolvedValueOnce([old])
    .mockResolvedValue([{ ...old, question: "Newer question" }]);
  const getAsk = mockAskReads([old]);
  const getIssue = mockIssueReads();
  const { queryClient, unmount } = renderInbox("/", { pane: false });
  const thread = ["ask-thread", old.id];
  try {
    await waitFor(() => expect(rowIds()).toEqual([old.id]));
    const inbox = inboxQuery().queryKey;
    const oldTime = queryClient.getQueryState(thread)?.dataUpdatedAt;
    expect(oldTime).toBeGreaterThan(0);
    await afterFrameAndTasks();
    // The list catches pointer movement and keeps the previous answer while the pointer travels.
    fireEvent.pointerMove(shortRow(old.id), { pointerType: "mouse" });
    await act(async () => {
      await queryClient.refetchQueries({ exact: true, queryKey: inbox });
    });
    expect(queryClient.getQueryState(inbox)?.dataUpdatedAt).toBeGreaterThan(oldTime ?? 0);
    expect(queryClient.getQueryData<InboxRow[]>(inbox)?.[0]?.question).toBe("Newer question");
    expect(shortRow(old.id)).toHaveTextContent("Older question");

    // A card using the held snapshot must not make that older thread look newly fetched.
    act(() => queryClient.removeQueries({ exact: true, queryKey: thread }));
    fireEvent.click(within(shortRow(old.id)).getByRole("checkbox"));
    await waitFor(() => expect(queryClient.getQueryState(thread)?.data).toBeDefined());
    expect(queryClient.getQueryState(thread)?.dataUpdatedAt).toBe(oldTime);
  } finally {
    unmount();
    getInbox.mockRestore();
    getAsk.mockRestore();
    getIssue.mockRestore();
  }
});

/** An unassigned ask row on an unassigned issue. */
function orphanAsk(id: string, key: string, question: string): InboxRow {
  return issueAsk(
    { id, issue: { assignee: null, key, title: "Nobody's issue" }, issue_key: key, question },
    null
  );
}

// An ask's question is a whole text, so its short row draws the question's tree with the task
// form's comment hidden (`task-comments.ts`): the line, its title and the name of the row's
// checkbox read as the same question whose tree has only that comment taken out of its JSON, the
// row beside it, and the question's own tree reads as it did.
for (const name of ["task-form-checked-heading", "task-form-unchecked-quote"]) {
  test(`below 1280 px a short row of a question of ${name} draws its task with the comment hidden`, async () => {
    const tree = formTree(name);
    const before = structuredClone(tree);
    const question = "Which way?";
    const reference = withoutFormComments(formTree(name));
    const rows = [
      inboxIssue("ask-a", "CORE-1", question, { question_tree: tree }),
      inboxIssue("ask-b", "CORE-2", question, { question_tree: reference }),
    ];
    const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
    const getAsk = mockAskReads(rows);
    const getIssue = mockIssueReads();
    const { unmount } = renderInbox();

    try {
      await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
      const preview = (id: string): HTMLElement => {
        const found = shortRow(id).querySelector<HTMLElement>("[data-markdown-preview]");
        if (found === null) throw new Error(`${id} draws no preview`);
        return found;
      };
      await waitFor(() => expect(preview("ask-a")).toHaveAttribute("title"));
      await waitFor(() => expect(preview("ask-b")).toHaveAttribute("title"));
      expect(preview("ask-a").innerHTML).toBe(preview("ask-b").innerHTML);
      expect(preview("ask-a").getAttribute("title")).toBe(preview("ask-b").getAttribute("title"));
      expect(preview("ask-a").textContent).toContain("CHARLIE");
      expect(preview("ask-a").textContent).not.toContain("<!--");
      const box = within(shortRow("ask-a")).getByRole("checkbox");
      await waitFor(() => expect(box.getAttribute("aria-label")).toContain("CHARLIE"));
      expect(box.getAttribute("aria-label")).not.toContain("<!--");
      expect(tree, "the question's tree reads as it did before").toEqual(before);
    } finally {
      unmount();
      getAsk.mockRestore();
      getInbox.mockRestore();
      getIssue.mockRestore();
    }
  });
}

test("below 1280 px the page lists short rows, and a row the reader opens is read in place of the list until Inbox takes them back to it", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  // A page under the Inbox in the history, so an entry the Inbox control wrote of its own
  // would show: one Back from the list must leave the Inbox.
  const { unmount } = renderInbox(["/agents", "/"]);

  try {
    const list = await screen.findByTestId("inbox-list");
    // The short rows the column's list draws, and nothing selected: no card, no pane.
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    expect(screen.queryByTestId("ask-ask-a")).not.toBeInTheDocument();
    expect(screen.queryByTestId("inbox-pane")).not.toBeInTheDocument();
    expect(selectedIds()).toEqual([]);
    expect(address()).toBe("/");

    await user.click(within(shortRow("ask-b")).getByText("Which format?"));
    const view = await screen.findByTestId("inbox-reading-view");
    expect(address()).toBe("/?item=ask-b");
    expect(within(view).getByTestId("ask-ask-b")).toBeTruthy();
    // In place of the list and the header line's search box, which stay mounted, hidden; the
    // title and the Done control stay drawn.
    expect(list.closest("[hidden]")).not.toBeNull();
    expect(
      screen.getByRole("searchbox", { hidden: true, name: "Search asks" }).closest("[hidden]")
    ).not.toBeNull();
    expect(
      screen.getByRole("heading", { hidden: true, level: 1, name: "Inbox" }).closest("[hidden]")
    ).toBeNull();
    expect(
      screen.getByRole("button", { hidden: true, name: "Done" }).closest("[hidden]")
    ).toBeNull();
    // The row the reader picked went with the list, so the view takes the focus.
    expect(screen.getByTestId("inbox-pane-scroller")).toHaveFocus();

    await user.click(within(view).getByRole("button", { name: "Back to the Inbox list" }));
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    expect(address()).toBe("/");
    expect(list.closest("[hidden]")).toBeNull();
    // Back at the row the reader left.
    expect(shortRow("ask-b")).toHaveFocus();
    // Through the entry the pick wrote, not over it: one Back from the list leaves the Inbox.
    await user.click(screen.getByRole("button", { name: "History back" }));
    expect(address()).toBe("/agents");
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below 1280 px the browser's Back and Escape leave the reading view for the row it showed, and Enter opens the focused row", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    await user.click(shortRow("ask-a"));
    await screen.findByTestId("inbox-reading-view");
    expect(address()).toBe("/?item=ask-a");

    await user.click(screen.getByRole("button", { name: "History back" }));
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    expect(address()).toBe("/");
    expect(shortRow("ask-a")).toHaveFocus();

    // The keyboard's pick: Enter on the focused row opens it, Escape is the list again.
    shortRow("ask-b").focus();
    await user.keyboard("{Enter}");
    const view = await screen.findByTestId("inbox-reading-view");
    expect(address()).toBe("/?item=ask-b");
    expect(within(view).getByTestId("ask-ask-b")).toBeTruthy();
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    expect(address()).toBe("/");
    expect(shortRow("ask-b")).toHaveFocus();
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below 1280 px an answer given in the reading view reads the next row, and the last one goes back to the list", async () => {
  const user = userEvent.setup();
  const first = inboxIssue("ask-a", "CORE-1", "Which approach?", {
    options: [{ label: "Ship" }, { label: "Hold" }],
  });
  const second = inboxIssue("ask-b", "CORE-2", "Which format?", {
    options: [{ label: "Markdown" }, { label: "PDF" }],
  });
  let served = [first, second];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads([first, second]);
  const getIssue = mockIssueReads();
  const answerAsk = answerAskAnswers().mockImplementation(async (id, input) => {
    const asked = id === first.id ? first : second;
    served = served.filter((row) => row.id !== id);
    return {
      ...asked,
      answer: {
        at: "2026-09-11T03:00:00Z",
        selected: input.selected ?? [],
        text: "",
        user: "alice",
      },
      state: "answered",
    };
  });
  const { unmount } = renderInbox();

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    await user.click(shortRow("ask-a"));
    const view = await screen.findByTestId("inbox-reading-view");
    // "Ship" is a Markdown label (`MarkdownBody`), unnamed until the lazy Markdown engine loads.
    await user.click(await within(view).findByRole("radio", { name: "Ship" }));
    await user.click(within(view).getByRole("button", { name: "Answer" }));

    // As the column does: the answered row leaves and the next one is read in its place.
    await waitFor(() => expect(address()).toBe("/?item=ask-b"));
    expect(rowIds()).toEqual(["ask-b"]);
    const next = screen.getByTestId("inbox-reading-view");
    expect(within(next).getByTestId("ask-ask-b")).toBeTruthy();

    await user.click(await within(next).findByRole("radio", { name: "PDF" }));
    await user.click(within(next).getByRole("button", { name: "Answer" }));

    // With nothing left to read, the list, which says so.
    await waitFor(() => expect(address()).toBe("/"));
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    expect(await screen.findByText("Nothing needs you")).toBeTruthy();
    expect(answerAsk).toHaveBeenCalledTimes(2);
  } finally {
    unmount();
    answerAsk.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below 1280 px a snooze from the reading view's head reads the next row, and the last one goes back to the list", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (id, { snoozed_until: until }) => {
    served = served.map((row) => (row.id === id ? { ...row, snoozed_until: until } : row));
    return { snoozed_until: until };
  });
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    await user.click(shortRow("ask-a"));
    const view = await screen.findByTestId("inbox-reading-view");
    await pickIn(
      user,
      () => within(view).getByLabelText("Snooze CORE-1: Which approach?"),
      "Tomorrow"
    );

    await waitFor(() => expect(address()).toBe("/?item=ask-b"));
    await pickIn(
      user,
      () =>
        within(screen.getByTestId("inbox-reading-view")).getByLabelText(
          "Snooze CORE-2: Which format?"
        ),
      "Tomorrow"
    );

    await waitFor(() => expect(address()).toBe("/"));
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    expect(headings()).toEqual(["Snoozed (2)"]);
    expect(snoozeAsk).toHaveBeenCalledTimes(2);
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
    snoozeAsk.mockRestore();
  }
});

test("below 1280 px a short row's checkbox marks the row without opening it, and x marks the row the reading view shows", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    await user.click(within(shortRow("ask-b")).getByRole("checkbox"));
    await screen.findByText("1 selected");
    expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument();
    expect(address()).toBe("/");

    await user.click(shortRow("ask-a"));
    await screen.findByTestId("inbox-reading-view");
    await user.keyboard("x");
    await user.keyboard("{Escape}");
    await screen.findByText("2 selected");
    for (const id of ["ask-a", "ask-b"]) {
      expect(within(shortRow(id)).getByRole("checkbox")).toBeChecked();
    }
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

// Below 1280 px with a row open, the page hides the list under the row's reading view, so the
// selection bar's hand-off reads the view. Clear selection lands the focus on the view's scroller
// for the open row, and not on a checkbox in the hidden list, from which a browser drops the
// focus to the page's body: with the open row marked last, and with another row, hidden in the
// list, marked last.
test("below 1280 px with a row open and a row marked, Clear selection on the bar lands the focus on the reading view's scroller", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    for (const marked of ["ask-b", "ask-a"]) {
      // Marked in the list, then `ask-b` opened.
      await user.click(within(shortRow(marked)).getByRole("checkbox"));
      await screen.findByText("1 selected");
      await user.click(shortRow("ask-b"));
      const view = await screen.findByTestId("inbox-reading-view");
      expect(view.getAttribute("data-inbox-reading-row")).toBe("ask-b");
      const mark = within(view).getByTestId("inbox-pane-scroller");
      const rowMark = hiddenRowMark("ask-b");
      if (marked === "ask-b") expect(rowMark).toBeChecked();
      else expect(rowMark).not.toBeChecked();

      await user.click(screen.getByRole("button", { name: "Clear selection" }));
      await waitFor(() =>
        expect(screen.queryByRole("toolbar", { name: "Selected rows" })).toBeNull()
      );
      await waitFor(() => expect(mark).toHaveFocus());
      expect(hiddenRowMark("ask-b")).not.toBeChecked();
      // The view the reader opened still stands: the press took nothing but the marks.
      expect(view.isConnected).toBe(true);

      await user.click(within(view).getByRole("button", { name: "Back to the Inbox list" }));
      await waitFor(() =>
        expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument()
      );
    }
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

/** Where `element` stands, as a string a failed assertion prints whole: in the reading view of
 *  the row it shows, in the list that view hides, or elsewhere on the page, with the element's
 *  accessible name; the body where nothing else holds the focus. */
function placeOf(element: Element | null): string {
  if (element === null || element === document.body) return "the body";
  const view = element.closest<HTMLElement>('[data-testid="inbox-reading-view"]');
  const part =
    view !== null
      ? `the view of ${view.dataset.inboxReadingRow}`
      : element.closest('[data-testid="inbox-list"]') !== null
        ? "the list"
        : "the page";
  return `${part}: ${element.getAttribute("aria-label") ?? element.tagName.toLowerCase()}`;
}

/** Every place the focus lands from now on (`placeOf`), until `stop`. */
function recordFocus(): { landed: string[]; stop: () => void } {
  const landed: string[] = [];
  const onFocus = (event: FocusEvent) => {
    if (event.target instanceof Element) landed.push(placeOf(event.target));
  };
  document.addEventListener("focusin", onFocus, true);
  return { landed, stop: () => document.removeEventListener("focusin", onFocus, true) };
}

/** The row the reading view shows, by its `rowId`, while one is drawn. */
function viewRow(): string | undefined {
  return screen.getByTestId("inbox-reading-view").dataset.inboxReadingRow;
}

/** The reading view's own stop: its scroller, where the bar's hand-off lands, since the view draws
 *  no mark of its own. */
function viewMark(): HTMLElement {
  return within(screen.getByTestId("inbox-reading-view")).getByTestId("inbox-pane-scroller");
}

/** A label lookup reaches the mark button even when the reading view hides the whole list. */
function hiddenRowMark(id: string): HTMLElement {
  return within(shortRow(id)).getByLabelText(/^Select /, { selector: 'button[role="checkbox"]' });
}

/** Serves `rows` to the Inbox with every snooze write of theirs held until `land`, after which
 *  each lands as Dispatch takes it and the Inbox reads its row back with its moment. */
function serveHeldSnoozes(rows: readonly InboxRow[]) {
  let served = [...rows];
  const landed = Promise.withResolvers<void>();
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (id, { snoozed_until: until }) => {
    await landed.promise;
    served = served.map((row) => (row.id === id ? { ...row, snoozed_until: until } : row));
    return { snoozed_until: until };
  });
  return {
    land: () =>
      act(async () => {
        landed.resolve();
        await landed.promise;
      }),
    restore: () => {
      getAsk.mockRestore();
      getInbox.mockRestore();
      getIssue.mockRestore();
      snoozeAsk.mockRestore();
    },
    snoozeAsk,
  };
}

/** The three asks the bar's Snooze cases list: the reader opens and marks the middle one. */
const SNOOZED_ROWS = [
  inboxIssue("ask-a", "CORE-1", "Which approach?"),
  inboxIssue("ask-b", "CORE-2", "Which format?"),
  inboxIssue("ask-c", "CORE-3", "Which name?"),
];

async function openSelectionActions(user: UserEvent) {
  await user.click(screen.getByRole("button", { name: "More selection actions" }));
  return within(screen.getByRole("dialog", { name: "More selection actions" }));
}

/** The movable reading-column fixture does not match the phone media query. */
function phoneViewport(): () => void {
  const { happyDOM, innerWidth } = window as unknown as {
    happyDOM: { setViewport: (size: { width: number }) => void };
    innerWidth: number;
  };
  happyDOM.setViewport({ width: 390 });
  return () => happyDOM.setViewport({ width: innerWidth });
}

/** Opens `ask-b` of `SNOOZED_ROWS`, marks it in its reading view, and picks the bar's Snooze,
 *  whose write `serveHeldSnoozes` holds: the bar stays up, and the row stays drawn in its view,
 *  while the write is out. Answers the view's scroller. */
async function snoozeOpenRow(user: UserEvent, phone = false): Promise<HTMLElement> {
  await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c"]));
  await user.click(shortRow("ask-b"));
  await screen.findByTestId("inbox-reading-view");
  const mark = viewMark();
  await user.click(mark);
  await user.keyboard("x");
  await screen.findByText("1 selected");
  const actions = phone ? await openSelectionActions(user) : screen;
  await pickIn(user, () => actions.getByLabelText("Snooze selected asks"), "Tomorrow");
  await screen.findByText("Snoozing 1…");
  expect(viewRow()).toBe("ask-b");
  return mark;
}

/** The root comment of the thread `id` on the issue `issueKey`, as the issue's comments read it. */
function rootComment(id: string, issueKey: string): Comment {
  return {
    ...commentDeliveryFields(),
    anchor: null,
    ask_id: null,
    author: { id: "bob", kind: "user" },
    body: "The retry budget is too small.",
    created_at: "2026-10-12T00:00:00Z",
    edited_at: null,
    id,
    issue_key: issueKey,
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
  };
}

/** Serves three threads, the ones the bar's Dismiss cases list, with every Dismiss write held
 *  until `restore`, so no read the landed press asks for draws the dismissed thread again. Where
 *  `roots` says so, each thread's root exists, so an opened thread draws its reply box in the
 *  view's scroller, the next stop after the scroller itself. Otherwise its root is missing. */
function serveThreads(roots = false): { restore: () => Promise<void> } {
  const threads = ["c1", "c2", "c3"].map((id) => replyRow(id));
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const listMyReplies = spyOn(api, "listMyReplies").mockResolvedValue({
    as_of: "2026-10-12T00:00:00Z",
    limit: 200,
    offset: 0,
    rows: threads,
    total: threads.length,
  });
  const getIssue = mockIssueReads();
  const getComment = mockCommentThreadReads(
    roots
      ? threads.map((thread) => ({ comment: rootComment(thread.thread_id, "CORE-1"), replies: [] }))
      : []
  );
  const settle = Promise.withResolvers<{ dismissed: number }>();
  answerInboxDismisses().mockReturnValue(settle.promise);
  return {
    restore: async () => {
      await act(async () => {
        settle.resolve({ dismissed: 1 });
      });
      getComment.mockRestore();
      getIssue.mockRestore();
      listMyReplies.mockRestore();
      getInbox.mockRestore();
    },
  };
}

/** Opens the middle thread `serveThreads` lists and marks it in its reading view. Answers its
 *  mark there. */
async function markOpenThread(user: UserEvent): Promise<HTMLElement> {
  await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c2", "reply:c3"]));
  await user.click(shortRow("reply:c2"));
  await screen.findByTestId("inbox-reading-view");
  expect(viewRow()).toBe("reply:c2");
  const mark = viewMark();
  await user.click(mark);
  await user.keyboard("x");
  await screen.findByText("1 selected");
  return mark;
}

// Below 1280 px the page draws the open row's reading view in the list's place and keeps the list
// mounted under `hidden`, where a browser drops a focus put in it to the page's body. The bar's
// Dismiss of the open row takes the row off the list, and the commit that does draws the list for
// that one commit, before the selection is handed on to the next row, whose view hides the list
// again in the commit after. The hand-off reads the open row from the selection, so its landing
// waits through that commit and is made on the next row's view's scroller. At 390 px the bar
// replaces the reading strip, which comes back when the bar goes.
test("at 390 px the bar's Dismiss of the open row lands on the next row's view's scroller, never in the hidden list", async () => {
  const user = userEvent.setup();
  const restoreViewport = phoneViewport();
  const threads = serveThreads();
  const { unmount } = renderInbox("/?group=none");
  const focus = recordFocus();
  try {
    await markOpenThread(user);
    expect(
      screen.getByTestId("inbox-reading-view").querySelector("[data-inbox-reading-bar]")
    ).toBeNull();
    const from = focus.landed.length;

    const panel = await openSelectionActions(user);
    await user.click(panel.getByRole("button", { name: "Dismiss selected threads" }));
    await waitFor(() => expect(viewRow()).toBe("reply:c3"));
    await waitFor(() => expect(placeOf(document.activeElement)).toBe(placeOf(viewMark())));
    expect(
      screen.getByTestId("inbox-reading-view").querySelector("[data-inbox-reading-bar]")
    ).not.toBeNull();
    // Still there once every frame and task the going asked for has run.
    await afterFrameAndTasks();
    expect(placeOf(document.activeElement)).toBe(placeOf(viewMark()));
    expect(focus.landed.slice(from).filter((place) => place.startsWith("the list"))).toEqual([]);
  } finally {
    focus.stop();
    await threads.restore();
    unmount();
    restoreViewport();
  }
});

// The same for the bar's Snooze of the open row: the bar stays up and the row stays drawn in its
// view while the write is out, and the commit the write lands in takes the row and the bar away
// together and draws the list for that one commit. The landing is made on the next row's view's
// scroller.
test.each([false, true])(
  "the bar's Snooze of the open row lands on the next row's view's scroller once the write lands, never in the hidden list (phone: %s)",
  async (phone) => {
    const user = userEvent.setup();
    const restoreViewport = phone ? phoneViewport() : movableReadingPaneWidth(1024).restore;
    const snoozes = serveHeldSnoozes(SNOOZED_ROWS);
    const { unmount } = renderInbox();
    const focus = recordFocus();
    try {
      await snoozeOpenRow(user, phone);
      const from = focus.landed.length;

      await snoozes.land();
      await waitFor(() => expect(viewRow()).toBe("ask-c"));
      await waitFor(() => expect(placeOf(document.activeElement)).toBe(placeOf(viewMark())));
      await afterFrameAndTasks();
      expect(placeOf(document.activeElement)).toBe(placeOf(viewMark()));
      expect(focus.landed.slice(from).filter((place) => place.startsWith("the list"))).toEqual([]);
    } finally {
      focus.stop();
      unmount();
      restoreViewport();
      snoozes.restore();
    }
  }
);

test("at 390 px h focuses Snooze selected asks with More selection actions already open", async () => {
  const user = userEvent.setup();
  const restoreViewport = phoneViewport();
  const snoozes = serveHeldSnoozes(SNOOZED_ROWS);
  const { unmount } = renderInbox();
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c"]));
    await user.click(shortRow("ask-b"));
    await screen.findByTestId("inbox-reading-view");
    viewMark().focus();
    await user.keyboard("x");
    // From a closed panel, h opens it and focuses its first action.
    await user.keyboard("h");
    const panel = within(screen.getByRole("dialog", { name: "More selection actions" }));
    const snooze = panel.getByLabelText("Snooze selected asks");
    expect(snooze).toHaveFocus();
    await user.tab();
    expect(panel.getByRole("button", { name: "Select all" })).toHaveFocus();
    // With the panel already open, h goes back to Snooze without toggling it shut.
    await user.keyboard("h");
    expect(snooze).toHaveFocus();
  } finally {
    unmount();
    restoreViewport();
    snoozes.restore();
  }
});

// At 390 px the selection bar stands in the reading strip's place while a row is marked, and holds
// the open item's Previous item, Next item and More after its Back. The reader's `x` on a control
// of the strip marks the open row, and the bar that comes takes the focus on the same control, now
// in the bar; their `x` there unmarks it, and the strip that comes back takes the focus on that
// control again. Each key arms the phone's hand-off between its bars (`Inbox`'s
// `armPhoneBarKey`), so each coming and going is the reader's own act. The strip's title link,
// which the bar does not hold, hands the focus to the reading view's scroller.
test("at 390 px x on a control of the reading strip moves the focus to the same control in the selection bar, and x there moves it back to the strip", async () => {
  const user = userEvent.setup();
  const restoreViewport = phoneViewport();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(SNOOZED_ROWS);
  const getAsk = mockAskReads(SNOOZED_ROWS);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();
  const bar = () => screen.queryByRole("toolbar", { name: "Selected rows" });
  const strip = () => {
    const drawn = screen
      .getByTestId("inbox-reading-view")
      .querySelector<HTMLElement>("[data-inbox-reading-bar]");
    if (drawn === null) throw new Error("the reading view draws no strip");
    return drawn;
  };
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c"]));
    await user.click(shortRow("ask-b"));
    await screen.findByTestId("inbox-reading-view");
    for (const name of ["Next item", "Previous item", "More", "Back to the Inbox list"]) {
      const inStrip = within(strip()).getByRole("button", { name });
      act(() => inStrip.focus());
      await user.keyboard("x");
      await screen.findByText("1 selected");
      const inBar = bar();
      if (inBar === null) throw new Error("x drew no selection bar");
      await waitFor(() => expect(within(inBar).getByRole("button", { name })).toHaveFocus());

      await user.keyboard("x");
      await waitFor(() => expect(bar()).toBeNull());
      await waitFor(() => expect(within(strip()).getByRole("button", { name })).toHaveFocus());
    }

    const title = within(strip()).getByRole("link", { name: /CORE-2/ });
    act(() => title.focus());
    await user.keyboard("x");
    await screen.findByText("1 selected");
    await waitFor(() => expect(placeOf(document.activeElement)).toBe(placeOf(viewMark())));
  } finally {
    unmount();
    disarm();
    restoreViewport();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

/** The open row's strip, at 390 px. */
function readingStrip(): HTMLElement {
  const drawn = screen
    .getByTestId("inbox-reading-view")
    .querySelector<HTMLElement>("[data-inbox-reading-bar]");
  if (drawn === null) throw new Error("the reading view draws no strip");
  return drawn;
}

/** Reports a scroll of `scroller` as a browser would: happy-dom scrolls nothing and reports none. */
function reportScroll(scroller: HTMLElement): void {
  act(() => {
    scroller.dispatchEvent(new Event("scroll"));
  });
}

// At 390 px the strip slides away from a scroll of the item the reader asked for, Skip to the
// answer's among them, which lets the column's placement go first. The scroll the placement
// itself writes while it holds the column (`thePlacementLeftItThere`) opens the row, which opens
// with the strip in place, so the strip stays for it, also where the browser reports it only after
// the placement has let go, as WebKit does once its next rendering update comes; a scroll nothing
// on the page wrote is somebody's move all the same. happy-dom scrolls nothing and reports no
// scroll, so each step writes the offset and reports the scroll as a browser would.
test("at 390 px the strip stays for the scroll the column's placement writes, reported before or after it lets go, and slides away from the page's next scroll and from one the page did not write", async () => {
  const user = userEvent.setup();
  const restoreViewport = phoneViewport();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(SNOOZED_ROWS);
  const getAsk = mockAskReads(SNOOZED_ROWS);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c"]));
    await user.click(shortRow("ask-b"));
    await screen.findByTestId("inbox-reading-view");
    const scroller = viewMark();

    const placement = holdSection(scroller);
    moveTheBox(scroller, 600);
    reportScroll(scroller);
    expect(readingStrip()).not.toHaveAttribute("data-inbox-strip-hidden");

    moveTheBox(scroller, 600);
    placement.release();
    reportScroll(scroller);
    expect(readingStrip()).not.toHaveAttribute("data-inbox-strip-hidden");

    moveTheBox(scroller, 600);
    reportScroll(scroller);
    expect(readingStrip()).toHaveAttribute("data-inbox-strip-hidden", "");

    scroller.scrollTop = 0;
    reportScroll(scroller);
    expect(readingStrip()).not.toHaveAttribute("data-inbox-strip-hidden");
    const next = holdSection(scroller);
    scroller.scrollTop = 600;
    reportScroll(scroller);
    expect(readingStrip()).toHaveAttribute("data-inbox-strip-hidden", "");
    next.release();
  } finally {
    unmount();
    disarm();
    restoreViewport();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

// A step to another row puts the column at its top before that row's placement holds it
// (`PhoneReadingView`'s `step`), and the browser can report the scroll of that write once the
// hold is on. A column at its top shows the strip, as any scroll up to there does: the
// placement's own write only ever keeps the strip from sliding away.
test("at 390 px a strip the reader slid away comes back with the page's write of the column to its top, though a placement holds the column when that scroll is reported", async () => {
  const user = userEvent.setup();
  const restoreViewport = phoneViewport();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(SNOOZED_ROWS);
  const getAsk = mockAskReads(SNOOZED_ROWS);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c"]));
    await user.click(shortRow("ask-b"));
    await screen.findByTestId("inbox-reading-view");
    const scroller = viewMark();
    scroller.scrollTop = 600;
    reportScroll(scroller);
    expect(readingStrip()).toHaveAttribute("data-inbox-strip-hidden", "");

    putTheBoxAt(scroller, 0);
    const placement = holdSection(scroller);
    reportScroll(scroller);
    expect(readingStrip()).not.toHaveAttribute("data-inbox-strip-hidden");
    placement.release();
  } finally {
    unmount();
    disarm();
    restoreViewport();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

// Each row opens with the strip in place. A reader who slid it away on one row, stepped to the
// next and back, comes back to the strip in place, even where nothing but the placement's own
// write - which keeps the strip where it stands - scrolls the column once they are back.
test("at 390 px a row the reader slid the strip away on opens again with its strip in place once they step away and back", async () => {
  const user = userEvent.setup();
  const restoreViewport = phoneViewport();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(SNOOZED_ROWS);
  const getAsk = mockAskReads(SNOOZED_ROWS);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c"]));
    await user.click(shortRow("ask-b"));
    await screen.findByTestId("inbox-reading-view");
    viewMark().scrollTop = 600;
    reportScroll(viewMark());
    expect(readingStrip()).toHaveAttribute("data-inbox-strip-hidden", "");

    await user.click(within(readingStrip()).getByRole("button", { name: "Next item" }));
    await waitFor(() => expect(viewRow()).toBe("ask-c"));
    await user.click(within(readingStrip()).getByRole("button", { name: "Previous item" }));
    await waitFor(() => expect(viewRow()).toBe("ask-b"));
    const scroller = viewMark();
    const placement = holdSection(scroller);
    moveTheBox(scroller, 600);
    reportScroll(scroller);
    expect(readingStrip()).not.toHaveAttribute("data-inbox-strip-hidden");
    placement.release();
  } finally {
    unmount();
    disarm();
    restoreViewport();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

// The column keeps the strip's band as its scroll padding while the strip is slid away too. A
// padding that left with the strip would let a scroll the page makes up the column, which shows
// the strip again, land its target under the returning strip, and a Skip to the answer's later
// re-run move the column by the band with no act of the reader's. happy-dom reads no Tailwind
// rule, so the row reads the class that gives the scroller its padding.
test("at 390 px the column keeps the strip's band as its scroll padding after the reader slides the strip away", async () => {
  const user = userEvent.setup();
  const restoreViewport = phoneViewport();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(SNOOZED_ROWS);
  const getAsk = mockAskReads(SNOOZED_ROWS);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();
  const padded = (scroller: HTMLElement) =>
    scroller.closest('[class*="[&_[data-testid=inbox-pane-scroller]]:scroll-pt-11"]') !== null;
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c"]));
    await user.click(shortRow("ask-b"));
    await screen.findByTestId("inbox-reading-view");
    const scroller = viewMark();
    expect(padded(scroller)).toBe(true);

    scroller.scrollTop = 600;
    reportScroll(scroller);
    expect(readingStrip()).toHaveAttribute("data-inbox-strip-hidden", "");
    expect(padded(scroller)).toBe(true);
  } finally {
    unmount();
    disarm();
    restoreViewport();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

// At 390 px the selection bar stands in the list's own bar's place while a row is marked. A click
// on a row's mark that moves no focus - a script's, as a browser row sends it - while Inbox options
// holds the focus is the reader's press all the same: it arms the phone's hand-off between its
// bars, so the bar that hides Inbox options takes the focus on its first control.
test("at 390 px a click on a row's mark that leaves the focus on Inbox options hands it to the selection bar's first control", async () => {
  const restoreViewport = phoneViewport();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(SNOOZED_ROWS);
  const getAsk = mockAskReads(SNOOZED_ROWS);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox("/?group=none");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c"]));
    const options = await screen.findByRole("button", { name: "Inbox options" });
    act(() => options.focus());
    const mark = within(shortRow("ask-b")).getByRole("checkbox");
    act(() => mark.click());
    await screen.findByText("1 selected");
    const bar = screen.getByRole("toolbar", { name: "Selected rows" });
    await waitFor(() => expect(within(bar).getByLabelText("Snooze selected asks")).toHaveFocus());
  } finally {
    unmount();
    disarm();
    restoreViewport();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

// The same bar over the open item, with another row marked and the focus on the bar's Next item.
// A refetch the reader did not cause takes the marked row off the list, so the selection empties
// and the bar goes with the Next item that held the focus, and the strip comes back with its own.
// That going is no act of the reader's, so the focus stays on the page's body and nothing
// scrolls, as `components/focus-place.ts` answers every such loss - also while a press of theirs
// in the Inbox is still live, as a Reply of theirs held in the open item keeps one: a live press
// is no record that the reader changed the marks (`useInboxSelection`'s `barByReader`).
test.each([
  ["no press of the reader's", false],
  ["a press of the reader's still live in the open item", true],
] as const)(
  "at 390 px a refetch that takes the marked row off the list takes the bar from the focus on its Next item with %s: the focus stays on the body and nothing scrolls",
  async (_press, live) => {
    const user = userEvent.setup();
    const restoreViewport = phoneViewport();
    let served: readonly InboxRow[] = SNOOZED_ROWS;
    const getInbox = spyOn(api, "getInbox").mockImplementation(async () => [...served]);
    const getAsk = mockAskReads(SNOOZED_ROWS);
    const getIssue = mockIssueReads();
    const scrolls: WatchedScroll[] = [];
    const stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
    const { queryClient, unmount } = renderInbox();
    let release = () => {};
    try {
      await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c"]));
      await user.click(within(shortRow("ask-a")).getByRole("checkbox"));
      await screen.findByText("1 selected");
      await user.click(shortRow("ask-b"));
      await screen.findByTestId("inbox-reading-view");
      const bar = screen.getByRole("toolbar", { name: "Selected rows" });
      const next = await within(bar).findByRole("button", { name: "Next item" });
      // Focused by the page's own call, not by a press: no press of the reader's is armed.
      act(() => next.focus());
      const view = screen.getByTestId("inbox-reading-view");
      if (live) {
        // A press in the open item with a hold on what answers its write, as a held Reply keeps one
        // (`useHeldThroughAnswer`).
        armHandOff(view);
        release = holdHandOff();
      }
      await afterFrameAndTasks();
      expect(next).toHaveFocus();
      // Read only the scrolls after the bar's Next item has taken the focus.
      scrolls.length = 0;

      served = SNOOZED_ROWS.filter((row) => row.id !== "ask-a");
      await act(async () => {
        expect(pressMadeIn(view)).toBe(live);
        await queryClient.refetchQueries({ queryKey: ["inbox"] });
      });
      await waitFor(() =>
        expect(screen.queryByRole("toolbar", { name: "Selected rows" })).toBeNull()
      );
      expect(rowIds()).toEqual(["ask-b", "ask-c"]);
      expect(viewRow()).toBe("ask-b");
      const strip = screen
        .getByTestId("inbox-reading-view")
        .querySelector<HTMLElement>("[data-inbox-reading-bar]");
      if (strip === null) throw new Error("the bar's going drew no strip");
      // The strip's own Next item, which could take the focus.
      expect(within(strip).getByRole("button", { name: "Next item" })).toBeEnabled();
      await afterFrameAndTasks();

      expect(placeOf(document.activeElement)).toBe("the body");
      expect(scrolls).toEqual([]);
    } finally {
      release();
      unmount();
      disarm();
      stopWatching();
      restoreViewport();
      getAsk.mockRestore();
      getInbox.mockRestore();
      getIssue.mockRestore();
    }
  }
);

// The bar's Dismiss of the open row goes with the bar, parks the focus on the scroller of the row's
// reading view while the row is still drawn, and owes the landing. Here the press's own apply waits
// on the reads it cancels (`useInboxDismiss`), so the row stays drawn in its view while the reader
// acts. Their wheel or key there is their act, read once it has been answered: it leaves the focus
// in the view, which is the open row for where the focus stands (`MarkedList`'s `row`), and that
// row is leaving, so the landing is owed again. The apply then takes the row away and its view
// with it, which drops the focus onto the body, and the landing is made on the next row's view's
// scroller.
test.each(["a wheel", "a key"] as const)(
  "at 390 px, with the landing of the bar's Dismiss of the open row owed, %s in the row's reading view owes it again, made on the next row's view's scroller once the row goes",
  async (reader) => {
    const user = userEvent.setup();
    const width = movableReadingPaneWidth(390);
    const threads = serveThreads();
    const { queryClient, unmount } = renderInbox("/?group=none");
    try {
      const mark = await markOpenThread(user);
      const apply = Promise.withResolvers<void>();
      const cancel = spyOn(queryClient, "cancelQueries").mockReturnValue(apply.promise);
      try {
        await user.click(screen.getByRole("button", { name: "Dismiss selected threads" }));
        expect(screen.queryByRole("toolbar", { name: "Selected rows" })).toBeNull();
        await waitFor(() => expect(placeOf(document.activeElement)).toBe(placeOf(mark)));
        if (reader === "a wheel") {
          mark.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
        } else {
          await user.keyboard("{ArrowDown}");
        }
        // Read once the act has been answered: the focus is still on the view's scroller, in the
        // leaving row.
        await afterFrameAndTasks();
        expect(placeOf(document.activeElement)).toBe(placeOf(mark));
        expect(viewRow()).toBe("reply:c2");
      } finally {
        cancel.mockRestore();
      }

      await act(async () => {
        apply.resolve();
        await apply.promise;
      });
      await waitFor(() => expect(viewRow()).toBe("reply:c3"));
      await waitFor(() => expect(placeOf(document.activeElement)).toBe(placeOf(viewMark())));
    } finally {
      await threads.restore();
      unmount();
      width.restore();
    }
  }
);

// The bar's Snooze of the open row keeps the bar up while its write is out, with the row still
// drawn in its reading view. The reader presses x on the view's scroller, which unticks the open
// row and leaves the focus on the scroller, in a row the press names as leaving: the view is that
// row for where the focus stands (`MarkedList`'s `row`). The write lands and takes the row, its
// view and the bar away in one commit, which drops the focus onto the body before the bar's going
// can read it. The hand-off remembered the scroller in its leaving row, so the going owes the
// landing, and it is made on the next row's view's scroller.
test("at 390 px, with the bar's Snooze of the open row out, an x on the view's scroller that unticks the open row owes the landing, made on the next row's view's scroller once the row goes", async () => {
  const user = userEvent.setup();
  const width = movableReadingPaneWidth(390);
  const snoozes = serveHeldSnoozes(SNOOZED_ROWS);
  const { unmount } = renderInbox();
  try {
    const mark = await snoozeOpenRow(user);
    await user.click(mark);
    await user.keyboard("x");
    expect(hiddenRowMark("ask-b")).not.toBeChecked();
    await afterFrameAndTasks();
    expect(placeOf(document.activeElement)).toBe(placeOf(mark));
    expect(screen.getByRole("toolbar", { name: "Selected rows" })).toBeInTheDocument();

    await snoozes.land();
    await waitFor(() => expect(viewRow()).toBe("ask-c"));
    await waitFor(() => expect(placeOf(document.activeElement)).toBe(placeOf(viewMark())));
  } finally {
    unmount();
    width.restore();
    snoozes.restore();
  }
});

/** Serves the three threads `serveThreads` lists as Dispatch holds them, each read of the Inbox's
 *  threads answering with what it holds then, and holds the Dismiss written over them until
 *  `land`, which takes the threads it names out of the Inbox and answers, or `refuse`, which
 *  answers Dispatch's refusal. `takeAway` takes one thread out as another device's Dismiss does:
 *  the Inbox's next read answers without it. */
function serveHeldDismiss() {
  let inbox: MyReplyRow[] = ["c1", "c2", "c3"].map((id) => replyRow(id));
  const read = (rows: readonly MyReplyRow[]): MyRepliesResponse => ({
    as_of: "2026-10-12T00:00:00Z",
    limit: 200,
    offset: 0,
    rows: [...rows],
    total: rows.length,
  });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const listMyReplies = spyOn(api, "listMyReplies").mockImplementation(async (page) =>
    read(page.state === "inbox" ? inbox : [])
  );
  const getIssue = mockIssueReads();
  const getComment = mockCommentThreadReads([]);
  const answer = Promise.withResolvers<{ dismissed: number }>();
  answerInboxDismisses().mockImplementation(async (body) => {
    const taken = await answer.promise;
    const named = new Set(body.threads);
    inbox = inbox.filter((row) => !named.has(`reply:${row.thread_id}`));
    return taken;
  });
  return {
    land: () =>
      act(async () => {
        answer.resolve({ dismissed: 2 });
        await answer.promise;
      }),
    refuse: () =>
      act(async () => {
        answer.reject(new ApiError(409, { error: "conflict" }));
        await answer.promise.catch(() => undefined);
      }),
    restore: () => {
      getComment.mockRestore();
      getIssue.mockRestore();
      listMyReplies.mockRestore();
      getInbox.mockRestore();
    },
    takeAway: (threadId: string) => {
      inbox = inbox.filter((row) => row.thread_id !== threadId);
    },
  };
}

/** Marks the first thread `serveHeldDismiss` lists in the list, then opens the middle one and
 *  marks it in its reading view, last. Answers its mark there. */
async function markTwoThreads(user: UserEvent): Promise<HTMLElement> {
  await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c2", "reply:c3"]));
  await user.click(within(shortRow("reply:c1")).getByRole("checkbox"));
  await screen.findByText("1 selected");
  await user.click(shortRow("reply:c2"));
  await screen.findByTestId("inbox-reading-view");
  expect(viewRow()).toBe("reply:c2");
  const mark = viewMark();
  await user.click(mark);
  await user.keyboard("x");
  await screen.findByText("2 selected");
  return mark;
}

/** The pointer travelling on over the list the reading view hides, as its motion hold hears it
 *  (`useMotionHold`): a move over the list of its rows, on no row. */
function travel(): void {
  const items = screen.getByTestId("inbox-list").querySelector("ul");
  if (items === null) throw new Error("the list draws no rows");
  fireEvent.pointerMove(items);
}

/** The pointer leaving that list, so its motion hold adopts the read it was holding back. */
function rest(): void {
  const root = screen.getByTestId("inbox-list").firstElementChild;
  if (root === null) throw new Error("the list has no rows' root");
  fireEvent.pointerLeave(root);
}

// The bar's Dismiss of the open row and of another marked row, while the pointer travels over the
// list the reading view hides: the list keeps the read it drew while the pointer moves
// (`useMotionHold`), so both rows stay drawn, the open one in its view, while the write is out and
// after it lands. The bar's going parks the focus on the open row's view's scroller and owes the
// landing, and the reader's wheel or key there owes it again. Dispatch takes the write, and the
// Dismiss names its rows until the page no longer draws them (`forgetDismissed`). The pointer
// rests, the list lets both rows go, and the selection is handed on to the next row only in the
// commit after that one. The open row stays named leaving until then, so the landing waits for
// the next row's view and is made on that view's scroller, and the focus is never left on the
// page's body.
test.each(["no act", "a wheel", "a key"] as const)(
  "at 390 px, with the bar's Dismiss of the open row and another row out while the pointer travels, %s, the write landing and the rows going lands the focus on the next row's view's scroller, never on the body",
  async (reader) => {
    const user = userEvent.setup();
    const width = movableReadingPaneWidth(390);
    const threads = serveHeldDismiss();
    const { unmount } = renderInbox("/?group=none");
    const focus = recordFocus();
    let moving: number | undefined;
    try {
      const mark = await markTwoThreads(user);
      travel();
      // Keep moving through the waits too, so a slow frame cannot end the hold before `rest`.
      moving = window.setInterval(travel, 100);
      await user.click(screen.getByRole("button", { name: "Dismiss selected threads" }));
      travel();
      expect(screen.queryByRole("toolbar", { name: "Selected rows" })).toBeNull();
      await waitFor(() => expect(placeOf(document.activeElement)).toBe(placeOf(mark)));
      travel();
      if (reader === "a wheel") {
        mark.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
      } else if (reader === "a key") {
        await user.keyboard("{ArrowDown}");
      }
      travel();
      // Read once the act has been answered: the focus is still on the view's scroller, in the
      // leaving row.
      await afterFrameAndTasks();
      travel();
      expect(placeOf(document.activeElement)).toBe(placeOf(mark));
      expect(viewRow()).toBe("reply:c2");

      // Dispatch takes the write while the list still draws both rows.
      await threads.land();
      travel();
      await afterFrameAndTasks();
      travel();
      expect(rowIds()).toEqual(["reply:c1", "reply:c2", "reply:c3"]);
      expect(viewRow()).toBe("reply:c2");
      const from = focus.landed.length;

      // The pointer rests, and the rows go.
      window.clearInterval(moving);
      rest();
      await waitFor(() => expect(viewRow()).toBe("reply:c3"));
      await waitFor(() => expect(placeOf(document.activeElement)).toBe(placeOf(viewMark())));
      // Still there once every frame and task the going asked for has run.
      await afterFrameAndTasks();
      expect(placeOf(document.activeElement)).toBe(placeOf(viewMark()));
      expect(rowIds()).toEqual(["reply:c3"]);
      expect(focus.landed.slice(from).filter((place) => place.startsWith("the list"))).toEqual([]);
    } finally {
      window.clearInterval(moving);
      focus.stop();
      await threads.land();
      unmount();
      width.restore();
      threads.restore();
    }
  }
);

// The open row taken away by another device's Dismiss, with the bar up over it and another marked
// row: no press of the reader's here names it, so the bar's hand-off never names it leaving and
// owes nothing. The view gives way to the list at the row's place, saying the row left, as for any
// row that leaves on its own, and nothing takes the focus: it stays on the body, no row or mark
// takes it (`components/focus-place.ts`'s doc has the rule).
test("at 390 px the open row another device dismissed is named leaving by nothing: the view gives way to the list at its place, and the bar's hand-off lands nothing", async () => {
  const user = userEvent.setup();
  const width = movableReadingPaneWidth(390);
  const threads = serveHeldDismiss();
  const { queryClient, unmount } = renderInbox("/?group=none");
  const focus = recordFocus();
  try {
    await markTwoThreads(user);
    const from = focus.landed.length;

    threads.takeAway("c2");
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: myRepliesKey });
    });
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    expect(screen.getByText("This item left your Inbox.").getAttribute("role")).toBe("status");
    // On the body once every frame and task the going asked for has run, with the bar still up
    // over the other marked row.
    await afterFrameAndTasks();
    expect(placeOf(document.activeElement)).toBe("the body");
    expect(rowIds()).toEqual(["reply:c1", "reply:c3"]);
    expect(screen.getByText("1 selected")).toBeInTheDocument();
    expect(focus.landed.slice(from)).toEqual([]);
  } finally {
    focus.stop();
    unmount();
    width.restore();
    threads.restore();
  }
});

// A refused Dismiss of the open row ends the row's name at the refusal: the rollback puts the rows
// back, the reading view still shows the row, and the landing the bar's going owed is made then,
// on the view's scroller there. Nothing is owed after it: a focus the page drops onto the body is
// left there by the commits that follow, where a landing still owed would park it on the scroller
// again.
test("at 390 px a refused Dismiss of the open row ends its name at the refusal: the landing is made on the scroller of the row's reading view, and nothing is owed after it", async () => {
  const user = userEvent.setup();
  const width = movableReadingPaneWidth(390);
  const threads = serveHeldDismiss();
  const { unmount } = renderInbox("/?group=none");
  let moving: number | undefined;
  try {
    const mark = await markTwoThreads(user);
    // The pointer keeps travelling over the hidden list, a move every 100 ms, so the hold never
    // finds it still for the 400 ms that would let it adopt the read it holds back.
    travel();
    moving = window.setInterval(travel, 100);
    await user.click(screen.getByRole("button", { name: "Dismiss selected threads" }));
    await waitFor(() => expect(placeOf(document.activeElement)).toBe(placeOf(mark)));

    await threads.refuse();
    await screen.findByText(/^Could not dismiss 2 threads: /);
    await afterFrameAndTasks();
    expect(viewRow()).toBe("reply:c2");
    expect(placeOf(document.activeElement)).toBe(placeOf(mark));
    // The pointer rests, and the read the list adopts holds every row again.
    window.clearInterval(moving);
    rest();
    await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c2", "reply:c3"]));
    expect(viewRow()).toBe("reply:c2");

    // The page drops the focus onto the body, and the list's next commits leave it there.
    act(() => mark.blur());
    expect(document.activeElement).toBe(document.body);
    travel();
    rest();
    await afterFrameAndTasks();
    expect(placeOf(document.activeElement)).toBe("the body");
    expect(viewRow()).toBe("reply:c2");
  } finally {
    window.clearInterval(moving);
    unmount();
    width.restore();
    threads.restore();
  }
});

test("below 1280 px Escape in the reading view's answer box is the box's, and leaves the view only from outside a text field", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    await user.click(shortRow("ask-a"));
    const view = await screen.findByTestId("inbox-reading-view");
    const box = view.querySelector<HTMLElement>("[data-ask-answer]");
    if (box === null) throw new Error("the reading view drew no answer box");
    await user.click(box);
    await user.keyboard("Ship it");

    // In the box Escape is the box's own: the view, the question, the words typed and the focus
    // all stay. Without the text-field guard the view's Escape would take the focus out of the
    // box to the view's scroller, the step out of the question card.
    await user.keyboard("{Escape}");
    expect(address()).toBe("/?item=ask-a");
    expect(screen.getByTestId("inbox-reading-view")).toBe(view);
    expect(within(view).getByTestId("ask-ask-a")).toBeTruthy();
    expect(box).toHaveValue("Ship it");
    expect(box).toHaveFocus();

    // From outside a text field it is the way back to the list, at the row the view showed.
    act(() => {
      screen.getByTestId("inbox-pane-scroller").focus();
    });
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    expect(address()).toBe("/");
    expect(shortRow("ask-a")).toHaveFocus();
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below 1280 px Assign to me in the reading view's head PATCHes the viewer's login", async () => {
  const user = userEvent.setup();
  // A row the server resolved nobody for, which is what "Assign to me" is drawn on (the drawer's
  // card row above says why such a row is an older server's).
  const orphan = issueAsk(
    {
      id: "ask-orphan",
      issue: { assignee: null, key: "CORE-3", title: "Nobody's issue" },
      issue_key: "CORE-3",
      question: "Orphan question?",
    },
    null
  );
  const rows = [orphan];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const { unmount } = renderInbox("/?assignee=unassigned");

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-orphan"]));
    // The short row carries no such control: the head of the view the row opens does.
    expect(
      within(shortRow("ask-orphan")).queryByRole("button", { name: "Assign CORE-3 to me" })
    ).toBeNull();
    await user.click(shortRow("ask-orphan"));
    const view = await screen.findByTestId("inbox-reading-view");
    await user.click(within(view).getByRole("button", { name: "Assign CORE-3 to me" }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-3", { assignee: "alice" }, keyedAttempt)
    );
    await act(async () => {
      save.resolve(narrowIssueOf(orphan, "alice"));
      await save.promise;
    });
  } finally {
    unmount();
    patchIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below 1280 px a row the column chose by itself is no row the reader opened: narrowing shows the list", async () => {
  const user = userEvent.setup();
  const width = movableReadingPaneWidth(1440);
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    // Beside the list the column shows the first row the reader can see, by itself.
    await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(address()).toBe("/?item=ask-a"));

    // Narrowed, the reader is shown the list, and the address drops the row they never picked.
    act(() => width.setWidth(1279));
    await waitFor(() => expect(address()).toBe("/"));
    expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument();
    expect(screen.getByTestId("inbox-list").closest("[hidden]")).toBeNull();

    // A row the reader picks beside the column is theirs, and narrowing keeps it open.
    act(() => width.setWidth(1440));
    await waitFor(() => expect(address()).toBe("/?item=ask-a"));
    await user.click(shortRow("ask-b"));
    await waitFor(() => expect(address()).toBe("/?item=ask-b"));
    act(() => width.setWidth(1279));
    const view = await screen.findByTestId("inbox-reading-view");
    expect(within(view).getByTestId("ask-ask-b")).toBeTruthy();
  } finally {
    unmount();
    width.restore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below 1280 px the way back from an opened row stays on the Inbox after a Back and a width change", async () => {
  const user = userEvent.setup();
  const width = movableReadingPaneWidth(1024);
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox(["/agents", "/"]);

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    await user.click(shortRow("ask-a"));
    await screen.findByTestId("inbox-reading-view");
    await user.click(screen.getByRole("button", { name: "History back" }));
    await waitFor(() => expect(address()).toBe("/"));

    // Wider, the column picks a row by itself over the list's entry; narrower again, the list.
    act(() => width.setWidth(1440));
    await waitFor(() => expect(address()).toBe("/?item=ask-a"));
    act(() => width.setWidth(1024));
    await waitFor(() => expect(address()).toBe("/"));
    expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument();

    // A row opened now goes back to that list, not past it.
    await user.click(shortRow("ask-b"));
    const view = await screen.findByTestId("inbox-reading-view");
    await user.click(within(view).getByRole("button", { name: "Back to the Inbox list" }));
    await waitFor(() => expect(address()).toBe("/"));
    await user.click(screen.getByRole("button", { name: "History back" }));
    expect(address()).toBe("/agents");
  } finally {
    unmount();
    width.restore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below 1280 px a reload onto an opened row keeps its way back: the Inbox control goes back through the entry the open pushed", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  // The history a reload keeps: the entry the open pushed holds its mark, the Inbox remounts.
  const { unmount } = renderInbox([
    "/agents",
    "/",
    { pathname: "/", search: "?item=ask-a", state: { inboxOverList: true } },
  ]);

  try {
    const view = await screen.findByTestId("inbox-reading-view");
    await user.click(within(view).getByRole("button", { name: "Back to the Inbox list" }));
    await waitFor(() => expect(address()).toBe("/"));
    await user.click(screen.getByRole("button", { name: "History back" }));
    expect(address()).toBe("/agents");
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below 1280 px Escape on an answer option steps out to the view and keeps the pick; the next Escape is the list", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?", {
      options: [{ label: "Ship" }, { label: "Hold" }],
    }),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a"]));
    await user.click(shortRow("ask-a"));
    const view = await screen.findByTestId("inbox-reading-view");
    const ship = await within(view).findByRole("radio", { name: "Ship" });
    await user.click(ship);
    expect(ship).toHaveFocus();

    await user.keyboard("{Escape}");
    expect(screen.getByTestId("inbox-reading-view")).toBe(view);
    expect(screen.getByTestId("inbox-pane-scroller")).toHaveFocus();
    expect(ship).toBeChecked();
    // Not a palette row: in the palette Escape closes the palette.
    expect(appKeymap.actions().map((action) => action.id)).not.toContain("leave-reading");

    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    expect(address()).toBe("/");
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below 1280 px Enter that opens a row leaves the focus where the next Enter reaches the answer box", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    shortRow("ask-b").focus();
    await user.keyboard("{Enter}");
    const view = await screen.findByTestId("inbox-reading-view");
    await waitFor(() => expect(screen.getByTestId("inbox-pane-scroller")).toHaveFocus());
    await user.keyboard("{Enter}");
    expect(view.querySelector("[data-ask-answer]")).toHaveFocus();
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

// The reading view draws no mark of its own: its scroller is where a pick and the bar's hand-off
// leave the focus, so every key the view's mark answered answers from there. `x` marks the open
// row and `x` again unmarks it, `j` and `k` step to the next and the previous row, and Enter puts
// the caret in the answer box. The scroller shows the ring of a focused control while it holds
// the focus: happy-dom reads `:focus-visible` as `:focus`, so that no ring follows a pointer's
// press is the browser rows' to read.
test("below 1280 px the reading view's scroller answers x, j, k and Enter, and draws the focus ring", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
    inboxIssue("ask-c", "CORE-3", "Which name?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();
  /** The scroller of the view drawn now, with the focus put on it. */
  const fromScroller = (): HTMLElement => {
    const scroller = within(screen.getByTestId("inbox-reading-view")).getByTestId(
      "inbox-pane-scroller"
    );
    act(() => scroller.focus());
    return scroller;
  };

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c"]));
    shortRow("ask-b").focus();
    await user.keyboard("{Enter}");
    const scroller = await screen.findByTestId("inbox-pane-scroller");
    await waitFor(() => expect(scroller).toHaveFocus());
    expect(scroller.matches(":focus-visible")).toBe(true);
    expect([...scroller.classList]).toEqual(
      expect.arrayContaining(["focus-visible:ring-2", ...focusVisibleRing.split(" ")])
    );

    fromScroller();
    await user.keyboard("x");
    expect(screen.getByRole("toolbar", { name: "Selected rows" })).toHaveTextContent("1 selected");
    expect(hiddenRowMark("ask-b")).toBeChecked();
    fromScroller();
    await user.keyboard("x");
    await waitFor(() =>
      expect(screen.queryByRole("toolbar", { name: "Selected rows" })).toBeNull()
    );
    expect(hiddenRowMark("ask-b")).not.toBeChecked();

    fromScroller();
    await user.keyboard("j");
    await waitFor(() => expect(viewRow()).toBe("ask-c"));
    fromScroller();
    await user.keyboard("k");
    await waitFor(() => expect(viewRow()).toBe("ask-b"));

    fromScroller();
    await user.keyboard("{Enter}");
    expect(
      screen.getByTestId("inbox-reading-view").querySelector("[data-ask-answer]")
    ).toHaveFocus();
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below 1280 px `h` on a focused ask row opens its view at the head's Snooze, and with rows marked reaches the bar the view shows", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    shortRow("ask-b").focus();
    await user.keyboard("h");
    const view = await screen.findByTestId("inbox-reading-view");
    expect(address()).toBe("/?item=ask-b");
    await waitFor(() => expect(document.activeElement?.matches("[data-inbox-snooze]")).toBe(true));
    expect(view.contains(document.activeElement)).toBe(true);

    // `x` marks the row the view shows, and the bar says so; the view itself draws no checkbox.
    screen.getByTestId("inbox-pane-scroller").focus();
    await user.keyboard("x");
    expect(within(view).queryByRole("checkbox", { name: /^Select / })).toBeNull();
    expect(screen.getByRole("toolbar", { name: "Selected rows" })).toHaveTextContent("1 selected");
    await user.keyboard("h");
    expect(screen.getByLabelText("Snooze selected asks")).toHaveFocus();
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below 1280 px a row the column handed its own pick on to is no row the reader opened either", async () => {
  const width = movableReadingPaneWidth(1440);
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { queryClient, unmount } = renderInbox();

  try {
    await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(address()).toBe("/?item=ask-a"));
    // The column's own pick leaves without the reader doing anything: the next row is shown.
    served = [rows[1] as InboxRow];
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    await waitFor(() => expect(address()).toBe("/?item=ask-b"));

    act(() => width.setWidth(1279));
    await waitFor(() => expect(address()).toBe("/"));
    expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument();
    expect(screen.getByTestId("inbox-list").closest("[hidden]")).toBeNull();
  } finally {
    unmount();
    width.restore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below 1280 px when the open row leaves an empty list, the list is back and its keys work", async () => {
  const user = userEvent.setup();
  const rows = [inboxIssue("ask-a", "CORE-1", "Which approach?")];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { queryClient, unmount } = renderInbox(["/agents", "/"]);

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a"]));
    await user.click(shortRow("ask-a"));
    await screen.findByTestId("inbox-reading-view");
    expect(address()).toBe("/?item=ask-a");

    // The server takes the last row away while it is open.
    served = [];
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    await waitFor(() => expect(address()).toBe("/"));
    expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument();
    // `f` reaches the search box again, and the way back from the list is the page before it.
    document.body.focus();
    await user.keyboard("f");
    expect(screen.getByRole("searchbox", { name: "Search asks" })).toHaveFocus();
    await user.click(screen.getByRole("button", { name: "History back" }));
    expect(address()).toBe("/agents");
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

// Before the first thread read lands the view cannot settle, so an open row that leaves on its own
// shows the list again while the selection still names it. That list is not hidden, so a row the
// focus rests in there is under the reader's hand, and a read that drops it keeps it (R1). The
// focus is the hand here, not the pointer, since a pointer moved onto a row holds the read itself
// until it settles (`useMotionHold`). The asks stand drawn from an earlier read while the first
// thread read is out (`asksReadBefore`: a reader who opened Done, then the list), and each read of
// the asks below is a second Inbox read beside that one, which answers while the first stays out.
test("below 1280 px the list drawn again while the first thread read is out keeps a dropped row under the focus", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
    inboxIssue("ask-c", "CORE-3", "Which owner?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const threads = holdThreadsRead();
  const { queryClient, unmount } = renderInbox("/", { asksReadBefore: rows });
  /** Reads the asks again: its own Inbox read, answered while the first thread read stays out. */
  const readAsksAgain = async () => {
    const read = threads.nextRead();
    let refetched = Promise.resolve();
    await act(async () => {
      refetched = queryClient.refetchQueries({ queryKey: ["inbox"] });
      await read.requested;
    });
    await read.land([]);
    await act(() => refetched);
  };

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c"]));
    await user.click(shortRow("ask-a"));
    await screen.findByTestId("inbox-reading-view");
    await user.unhover(shortRow("ask-a"));

    // The server takes the open row away: the view gives way to the list, which is drawn, while
    // the address still names the row the view showed.
    served = rows.slice(1);
    await readAsksAgain();
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    expect(address()).toBe("/?item=ask-a");
    expect(screen.getByTestId("inbox-list").closest("[hidden]")).toBeNull();
    expect(rowIds()).toEqual(["ask-b", "ask-c"]);

    // The focus rests in a row, and a read drops both: the row under the focus stays where the
    // reader saw it, and the other row goes, so the read was drawn.
    act(() => shortRow("ask-b").focus());
    served = [];
    await readAsksAgain();
    await waitFor(() => expect(rowIds()).toEqual(["ask-b"]));
    expect(shortRow("ask-b")).toHaveFocus();

    // Once the focus leaves it, the row goes.
    act(() => document.body.focus());
    await waitFor(() => expect(rowIds()).toEqual([]));
  } finally {
    unmount();
    threads.restore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below 1280 px `1`-`9` and `y` on a focused ask row open it and act in its view", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?", {
      options: [{ label: "Ship" }, { label: "Hold" }],
    }),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    shortRow("ask-a").focus();
    await user.keyboard("2");
    const view = await screen.findByTestId("inbox-reading-view");
    expect(address()).toBe("/?item=ask-a");
    await waitFor(() =>
      expect((within(view).getByRole("radio", { name: "Hold" }) as HTMLInputElement).checked).toBe(
        true
      )
    );

    await user.click(within(view).getByRole("button", { name: "Back to the Inbox list" }));
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    shortRow("ask-b").focus();
    await user.keyboard("y");
    const next = await screen.findByTestId("inbox-reading-view");
    expect(address()).toBe("/?item=ask-b");
    // The head's copy control was pressed: it says how the copy went.
    expect(await within(next).findByText(/^(Copied|Copy failed - select the text)$/)).toBeTruthy();
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

// A pick of a decision block's option waits for the block, which the view draws only once the
// block's document is read; here that read fails, and the question's own card stands in its
// place. Meanwhile the reader moved the focus to Un-snooze in the view's head, which a live
// update took away: the reader's other session ended the snooze, and the Inbox was read again
// without it. The focus on the body as the card draws is that update's doing, so the pick presses
// no option and moves no focus.
test("below 1280 px a pick whose option draws after a live update took away the control the reader moved to presses nothing and leaves the focus on the body", async () => {
  const user = userEvent.setup();
  const open = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const decision = inboxIssue("ask-d", "CORE-3", "Ship behind a flag?", {
    block_artifact: { id: "artifact-1", primary: true, slug: "spec" },
    block_id: "ship_it",
    options: [{ label: "Ship" }, { label: "Hold" }],
    snoozed_until: soon(),
  });
  let served: InboxRow[] = [open, decision];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads([open, decision]);
  const getIssue = mockIssueReads();
  const documentRead = Promise.withResolvers<never>();
  const getArtifact = spyOn(api, "getArtifact").mockImplementation(() => documentRead.promise);
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "",
    token: "",
    unsettled: true,
    version: null,
  });
  // The card reads the decision block's own question from the same document
  // (`block-question.ts`), and that read fails as the document's does: the card draws the ask's
  // own question.
  const getArtifactTextWithBlocks = spyOn(api, "getArtifactTextWithBlocks").mockRejectedValue(
    new Error("DOCUMENT_UNLOADABLE")
  );
  const { queryClient, unmount } = renderInbox();

  try {
    await waitFor(() => expect(rowIds()).toContain("ask-a"));
    await user.click(screen.getByRole("button", { name: /^Snoozed \(1\)/ }));
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-d"]));
    shortRow("ask-d").focus();
    await user.keyboard("2");
    const view = await screen.findByTestId("inbox-reading-view");
    // The view draws its head and a skeleton while the block's document is read.
    await waitFor(() => expect(getArtifact).toHaveBeenCalledWith("artifact-1"));
    expect(view.querySelector("[data-ask-option]")).toBeNull();

    const unsnooze = within(view).getByRole("button", { name: /^Un-snooze / });
    act(() => unsnooze.focus());
    served = [open, { ...decision, snoozed_until: null }];
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    expect(within(view).queryByRole("button", { name: /^Un-snooze / })).toBeNull();
    expect(document.activeElement).toBe(document.body);

    await act(async () => {
      documentRead.reject(new Error("DOCUMENT_UNLOADABLE"));
      await documentRead.promise.catch(() => undefined);
    });
    const hold = (await within(view).findByRole("radio", { name: "Hold" })) as HTMLInputElement;
    expect(hold.checked).toBe(false);
    expect(document.activeElement).toBe(document.body);
  } finally {
    unmount();
    getArtifactTextWithBlocks.mockRestore();
    getArtifactText.mockRestore();
    getArtifact.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below 1280 px the reader's own Assign to me under Unassigned moves the view to the next row, as the column does, and says nothing left", async () => {
  const user = userEvent.setup();
  const rows = [
    orphanAsk("ask-oa", "CORE-3", "First orphan?"),
    orphanAsk("ask-ob", "CORE-4", "Second orphan?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const { unmount } = renderInbox("/?assignee=unassigned");

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-oa", "ask-ob"]));
    await user.click(shortRow("ask-oa"));
    const view = await screen.findByTestId("inbox-reading-view");
    await user.click(within(view).getByRole("button", { name: "Assign CORE-3 to me" }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-3", { assignee: "alice" }, keyedAttempt)
    );
    getInbox.mockResolvedValue([
      {
        ...(rows[0] as InboxRow),
        issue: { assignee: "alice", key: "CORE-3", title: "Nobody's issue" },
        waiting_on_person: "alice",
      },
      rows[1] as InboxRow,
    ]);
    await act(async () => {
      save.resolve(narrowIssueOf(rows[0] as InboxRow, "alice"));
      await save.promise;
    });

    await waitFor(() => expect(address()).toBe("/?item=ask-ob&assignee=unassigned"));
    expect(screen.getByTestId("inbox-reading-view").getAttribute("data-inbox-reading-row")).toBe(
      "ask-ob"
    );
    expect(screen.queryByText("This item left your Inbox.")).toBeNull();
  } finally {
    unmount();
    patchIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below 1280 px an open row that only leaves the list's filter goes back to the list without saying it left the Inbox", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?", { priority: 1 }),
    inboxIssue("ask-b", "CORE-2", "Which format?", { priority: 1 }),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { queryClient, unmount } = renderInbox("/?priority=P1");

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    await user.click(shortRow("ask-a"));
    await screen.findByTestId("inbox-reading-view");
    await user.unhover(shortRow("ask-a"));

    // Somebody else moves the issue to P2: the question is still the reader's, out of P1.
    served = [{ ...(rows[0] as InboxRow), priority: 2 }, rows[1] as InboxRow];
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    expect(address()).toBe("/?priority=P1");
    expect(screen.queryByText("This item left your Inbox.")).toBeNull();
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("a search typed beside the column keeps the column's own pick, so narrowing shows the list and leaves the focus in the search box", async () => {
  const user = userEvent.setup();
  const width = movableReadingPaneWidth(1440);
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(address()).toBe("/?item=ask-a"));
    const search = screen.getByRole("searchbox", { name: "Search asks" });
    await user.type(search, "approach");
    await waitFor(() => expect(address()).toBe("/?item=ask-a&q=approach"));

    // Narrowing drops the column's own pick, which no reading view was ever drawn for: the
    // reader is still typing, so the focus stays in the box rather than moving to a row.
    act(() => width.setWidth(1279));
    await waitFor(() => expect(address()).toBe("/?q=approach"));
    expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument();
    expect(screen.getByTestId("inbox-list").closest("[hidden]")).toBeNull();
    expect(search).toHaveFocus();
  } finally {
    unmount();
    width.restore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("a search typed over a row opened below 1280 px keeps its way back: the Inbox control goes back through the open's entry", async () => {
  const user = userEvent.setup();
  const width = movableReadingPaneWidth(1024);
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox(["/agents", "/"]);

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    await user.click(shortRow("ask-a"));
    await screen.findByTestId("inbox-reading-view");
    act(() => width.setWidth(1440));
    await screen.findByTestId("inbox-pane");
    await user.type(screen.getByRole("searchbox", { name: "Search asks" }), "approach");
    await waitFor(() => expect(address()).toBe("/?item=ask-a&q=approach"));
    act(() => width.setWidth(1024));
    const view = await screen.findByTestId("inbox-reading-view");

    await user.click(within(view).getByRole("button", { name: "Back to the Inbox list" }));
    await waitFor(() => expect(address()).toBe("/"));
    await user.click(screen.getByRole("button", { name: "History back" }));
    expect(address()).toBe("/agents");
  } finally {
    unmount();
    width.restore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below 1280 px Escape on the view head's Snooze goes back to the list, at the row", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    shortRow("ask-b").focus();
    await user.keyboard("h");
    await screen.findByTestId("inbox-reading-view");
    await waitFor(() => expect(document.activeElement?.matches("[data-inbox-snooze]")).toBe(true));

    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    expect(address()).toBe("/");
    expect(shortRow("ask-b")).toHaveFocus();
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

// The server takes the open question away with nothing of the reader's on it: the list comes back
// at its place and says the row left, and the page moves no focus and scrolls nothing
// (`components/focus-place.ts`'s doc has the rule).
test("below 1280 px an open row that leaves on its own brings the list back at its place and says so, with the focus on the body and nothing scrolled", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const scrolls: WatchedScroll[] = [];
  const stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
  const { queryClient, unmount } = renderInbox(["/agents", "/"]);

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    await user.click(shortRow("ask-a"));
    await screen.findByTestId("inbox-reading-view");
    await user.unhover(shortRow("ask-a"));
    // Read only the scrolls from the server's move on.
    scrolls.length = 0;

    // The server takes the open question away; the reader did nothing to it.
    served = [rows[1] as InboxRow];
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    expect(address()).toBe("/");
    expect(screen.getByText("This item left your Inbox.").getAttribute("role")).toBe("status");
    await afterFrameAndTasks();
    expect(placeOf(document.activeElement)).toBe("the body");
    expect(scrolls).toEqual([]);
    await user.click(screen.getByRole("button", { name: "History back" }));
    expect(address()).toBe("/agents");
  } finally {
    unmount();
    stopWatching();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test.each(["another row stays", "no row stays"] as const)(
  "below 1280 px a remote withdrawal drops the reading view's stranded caret when %s, with the focus on the body",
  async (remaining) => {
    const user = userEvent.setup();
    const rows = [
      inboxIssue("ask-a", "CORE-1", "Which approach?"),
      inboxIssue("ask-b", "CORE-2", "Which format?"),
    ];
    let served: InboxRow[] = rows;
    const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
    const getAsk = mockAskReads(rows);
    const getIssue = mockIssueReads();
    const { queryClient, unmount } = renderInbox();
    const selection = window.getSelection();

    try {
      await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
      await user.click(shortRow("ask-a"));
      const view = await screen.findByTestId("inbox-reading-view");
      await user.unhover(shortRow("ask-a"));
      const box = view.querySelector<HTMLElement>("[data-ask-answer]");
      const region = view.parentElement;
      if (box === null || region === null) throw new Error("the reading view drew no answer box");
      act(() => box.focus());
      expect(box).toHaveFocus();

      // happy-dom does not move a live range as DOM leaves. Put the caret at the boundary
      // where removing the view leaves it in the browser: its index in the list's container.
      const range = document.createRange();
      range.setStart(region, [...region.childNodes].indexOf(view));
      range.collapse(true);
      act(() => {
        selection?.removeAllRanges();
        selection?.addRange(range);
      });
      expect(selection?.rangeCount, "SETUP: the view leaves a selection range to drop").toBe(1);
      expect(selection?.isCollapsed, "SETUP: the stranded range is a caret, not a highlight").toBe(
        true
      );

      served = remaining === "another row stays" ? [rows[1] as InboxRow] : [];
      await act(async () => {
        await queryClient.refetchQueries({ queryKey: ["inbox"] });
      });
      await waitFor(() =>
        expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument()
      );
      await afterFrameAndTasks();
      expect(document.activeElement).toBe(document.body);
      expect(selection?.rangeCount, "the withdrawn reading view leaves no stranded caret").toBe(0);
    } finally {
      unmount();
      selection?.removeAllRanges();
      getAsk.mockRestore();
      getInbox.mockRestore();
      getIssue.mockRestore();
    }
  }
);

test("below 1280 px a remote withdrawal keeps the reader's highlight in the list", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { queryClient, unmount } = renderInbox();
  const selection = window.getSelection();

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    await user.click(shortRow("ask-a"));
    const view = await screen.findByTestId("inbox-reading-view");
    await user.unhover(shortRow("ask-a"));
    const box = view.querySelector<HTMLElement>("[data-ask-answer]");
    if (box === null) throw new Error("the reading view drew no answer box");
    act(() => box.focus());
    act(() => selectWords(document.body, '[data-inbox-row="ask-b"]'));
    expect(selection?.isCollapsed, "SETUP: the reader highlighted words in the list").toBe(false);
    const range = selection?.getRangeAt(0);
    const words = selection?.toString();
    expect(words).toContain("Which format?");

    served = [rows[1] as InboxRow];
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(document.body);
    expect(selection?.rangeCount, "the withdrawal keeps the reader's highlighted range").toBe(1);
    expect(selection?.getRangeAt(0)).toBe(range);
    expect(selection?.toString()).toBe(words);
  } finally {
    unmount();
    selection?.removeAllRanges();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test.each(["a focused control", "an editable host"] as const)(
  "below 1280 px a remote withdrawal keeps a caret belonging to %s",
  async (place) => {
    const user = userEvent.setup();
    const rows = [
      inboxIssue("ask-a", "CORE-1", "Which approach?"),
      inboxIssue("ask-b", "CORE-2", "Which format?"),
    ];
    let served: InboxRow[] = rows;
    const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
    const getAsk = mockAskReads(rows);
    const getIssue = mockIssueReads();
    const { queryClient, unmount } = renderInbox();
    const selection = window.getSelection();
    const editor = document.createElement("div");
    editor.contentEditable = "true";
    editor.textContent = "The reader's draft";
    document.body.append(editor);

    try {
      await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
      await user.click(shortRow("ask-a"));
      const view = await screen.findByTestId("inbox-reading-view");
      await user.unhover(shortRow("ask-a"));
      const focused = screen.getByRole("button", { name: "History back" });
      const box = view.querySelector<HTMLElement>("[data-ask-answer]");
      if (box === null) throw new Error("the reading view drew no answer box");
      act(() => (place === "a focused control" ? focused : box).focus());
      const range = document.createRange();
      range.selectNodeContents(place === "an editable host" ? editor : shortRow("ask-b"));
      range.collapse(true);
      act(() => {
        selection?.removeAllRanges();
        selection?.addRange(range);
      });
      expect(selection?.rangeCount).toBe(1);
      expect(selection?.isCollapsed).toBe(true);
      const caret = selection?.getRangeAt(0);

      served = [rows[1] as InboxRow];
      await act(async () => {
        await queryClient.refetchQueries({ queryKey: ["inbox"] });
      });
      await waitFor(() =>
        expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument()
      );
      await afterFrameAndTasks();
      expect(document.activeElement).toBe(place === "a focused control" ? focused : document.body);
      expect(selection?.rangeCount, `the withdrawal keeps the caret in ${place}`).toBe(1);
      expect(selection?.getRangeAt(0)).toBe(caret);
    } finally {
      unmount();
      editor.remove();
      selection?.removeAllRanges();
      getAsk.mockRestore();
      getInbox.mockRestore();
      getIssue.mockRestore();
    }
  }
);

test.each(["Back", "Escape"] as const)(
  "below 1280 px the reader's own %s keeps the caret and returns the focus to the row",
  async (leave) => {
    const user = userEvent.setup();
    const rows = [
      inboxIssue("ask-a", "CORE-1", "Which approach?"),
      inboxIssue("ask-b", "CORE-2", "Which format?"),
    ];
    const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
    const getAsk = mockAskReads(rows);
    const getIssue = mockIssueReads();
    const { unmount } = renderInbox();
    const selection = window.getSelection();

    try {
      await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
      await user.click(shortRow("ask-a"));
      await screen.findByTestId("inbox-reading-view");
      const range = document.createRange();
      range.selectNodeContents(shortRow("ask-b"));
      range.collapse(true);
      act(() => {
        selection?.removeAllRanges();
        selection?.addRange(range);
      });
      const caret = selection?.getRangeAt(0);
      expect(selection?.rangeCount, "SETUP: the reader leaves with a caret in the list").toBe(1);
      if (leave === "Back") {
        // A browser's Back changes neither focus nor selection. The probe calls that same step.
        act(() => screen.getByRole("button", { name: "History back" }).click());
      } else {
        await user.keyboard("{Escape}");
      }
      await waitFor(() =>
        expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument()
      );
      expect(address()).toBe("/");
      expect(shortRow("ask-a")).toHaveFocus();
      expect(selection?.rangeCount, "the reader's own leave keeps its selection behavior").toBe(1);
      expect(selection?.getRangeAt(0)).toBe(caret);
    } finally {
      unmount();
      selection?.removeAllRanges();
      getAsk.mockRestore();
      getInbox.mockRestore();
      getIssue.mockRestore();
    }
  }
);

test("below 1280 px an open row the reader's own Assign to me left in the list, withdrawn later, brings the list back and says it left", async () => {
  const user = userEvent.setup();
  const rows = [
    orphanAsk("ask-oa", "CORE-3", "First orphan?"),
    orphanAsk("ask-ob", "CORE-4", "Second orphan?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  // Everyone: no assignee narrowing, so the question the reader takes stays listed.
  const { queryClient, unmount } = renderInbox("/?assignee=everyone");

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-oa", "ask-ob"]));
    await user.click(shortRow("ask-oa"));
    const view = await screen.findByTestId("inbox-reading-view");
    await user.unhover(shortRow("ask-oa"));
    await user.click(within(view).getByRole("button", { name: "Assign CORE-3 to me" }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-3", { assignee: "alice" }, keyedAttempt)
    );
    served = [
      {
        ...(rows[0] as InboxRow),
        issue: { assignee: "alice", key: "CORE-3", title: "Nobody's issue" },
        waiting_on_person: "alice",
      },
      rows[1] as InboxRow,
    ];
    await act(async () => {
      save.resolve(narrowIssueOf(rows[0] as InboxRow, "alice"));
      await save.promise;
    });
    // The question the reader took stays in their list, and open.
    await waitFor(() =>
      expect(within(view).queryByRole("button", { name: /Assign CORE-3 to me/ })).toBeNull()
    );
    expect(address()).toBe("/?item=ask-oa&assignee=everyone");

    // The agent then withdraws it. The reader's write is over, so this is the server's move: the
    // list comes back and says so, rather than the view swapping in a question they never opened.
    served = [rows[1] as InboxRow];
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    expect(address()).toBe("/?assignee=everyone");
    expect(screen.getByText("This item left your Inbox.")).toBeTruthy();
  } finally {
    unmount();
    patchIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

// A write marks its ask as the reader's own while it is pending or failed (`AskWrites.live`): a
// refused Assign to me is still the reader's write, so the row leaving after it is their own
// move, and the view moves on as it does for a write that is out.
test("below 1280 px an open row whose own Assign to me was refused, withdrawn later, moves the view to the next row and says nothing left", async () => {
  const user = userEvent.setup();
  const rows = [
    orphanAsk("ask-oa", "CORE-3", "First orphan?"),
    orphanAsk("ask-ob", "CORE-4", "Second orphan?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  // Everyone: no assignee narrowing, so the question stays listed through the write.
  const { queryClient, unmount } = renderInbox("/?assignee=everyone");

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-oa", "ask-ob"]));
    await user.click(shortRow("ask-oa"));
    const view = await screen.findByTestId("inbox-reading-view");
    await user.unhover(shortRow("ask-oa"));
    await user.click(within(view).getByRole("button", { name: "Assign CORE-3 to me" }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-3", { assignee: "alice" }, keyedAttempt)
    );
    await act(async () => {
      save.reject(
        new ApiError(409, { code: "ISSUE_CLOSED", error: "CORE-3 is closed; reopen it first" })
      );
      await save.promise.catch(() => undefined);
    });
    // Refused: the question is still listed and open, with the reason on it.
    expect(await within(view).findByRole("alert")).toHaveTextContent(
      "CORE-3 is closed; reopen it first"
    );
    expect(address()).toBe("/?item=ask-oa&assignee=everyone");

    // The agent then withdraws it. The refused write is still the reader's, so the view moves to
    // the next row and says nothing left.
    served = [rows[1] as InboxRow];
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    await waitFor(() => expect(address()).toBe("/?item=ask-ob&assignee=everyone"));
    expect(screen.getByTestId("inbox-reading-view").getAttribute("data-inbox-reading-row")).toBe(
      "ask-ob"
    );
    expect(screen.queryByText("This item left your Inbox.")).toBeNull();
  } finally {
    unmount();
    patchIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below 1280 px the line saying the open row left is a live region that is always there, and the reader's next key or a wider window ends it", async () => {
  const user = userEvent.setup();
  const width = movableReadingPaneWidth(1024);
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
    inboxIssue("ask-c", "CORE-3", "Which owner?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { queryClient, unmount } = renderInbox();
  const line = () => document.querySelector("[data-inbox-row-left]");
  const withdraw = async (id: string) => {
    await user.click(shortRow(id));
    await screen.findByTestId("inbox-reading-view");
    await user.unhover(shortRow(id));
    served = served.filter((row) => row.id !== id);
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    await waitFor(() => expect(line()?.textContent).toBe("This item left your Inbox."));
  };

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c"]));
    // The region is there before it has anything to say, so a screen reader hears the line as
    // it appears in it.
    expect(line()?.getAttribute("role")).toBe("status");
    expect(line()?.textContent).toBe("");

    await withdraw("ask-a");
    await user.keyboard("j");
    expect(line()?.textContent).toBe("");
    expect(line()?.getAttribute("role")).toBe("status");

    await withdraw("ask-b");
    act(() => width.setWidth(1440));
    await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(line()?.textContent).toBe(""));
  } finally {
    unmount();
    width.restore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below 1280 px `h` on a snoozed row opens nothing, and leaves no Snooze for a later row to take the focus to", async () => {
  const user = userEvent.setup();
  const open = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const later = inboxIssue("ask-later", "CORE-2", "Which format?", { snoozed_until: soon() });
  const rows = [open, later];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await waitFor(() => expect(rowIds()).toContain("ask-a"));
    await user.click(screen.getByRole("button", { name: /^Snoozed \(1\)/ }));
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-later"]));
    shortRow("ask-later").focus();
    await user.keyboard("h");
    expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument();
    expect(address()).toBe("/");

    await user.keyboard("k");
    await user.keyboard("{Enter}");
    await screen.findByTestId("inbox-reading-view");
    await waitFor(() => expect(screen.getByTestId("inbox-pane-scroller")).toHaveFocus());
    expect(document.activeElement?.matches("[data-inbox-snooze]")).toBe(false);
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("beside the column, Back over a row opened below 1280 px goes back past it", async () => {
  const user = userEvent.setup();
  const width = movableReadingPaneWidth(1024);
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox(["/agents", "/"]);

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    await user.click(shortRow("ask-b"));
    await screen.findByTestId("inbox-reading-view");
    expect(address()).toBe("/?item=ask-b");
    act(() => width.setWidth(1440));
    await screen.findByTestId("inbox-pane");

    await user.click(screen.getByRole("button", { name: "History back" }));
    await waitFor(() => expect(address()).toBe("/?item=ask-a"));
    act(() => width.setWidth(1024));
    await waitFor(() => expect(address()).toBe("/"));
    expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "History back" }));
    expect(address()).toBe("/agents");
  } finally {
    unmount();
    width.restore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below 1280 px a return onto a thread row whose read lands after the asks' opens that row, with its way back", async () => {
  const user = userEvent.setup();
  const rows = [inboxIssue("ask-a", "CORE-1", "Which approach?")];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const getComment = mockCommentThreadReads([]);
  const threads = holdThreadsRead();
  // The history a reload or a Back keeps: the entry the open pushed over the list's own names the
  // thread. The asks stand drawn from an earlier read (`asksReadBefore`: a reader who opened Done,
  // then came back), and the threads' first read is still out.
  const { unmount } = renderInbox(
    ["/agents", "/", { pathname: "/", search: "?item=reply:c1", state: { inboxOverList: true } }],
    { asksReadBefore: rows }
  );

  try {
    // The asks are drawn and the list draws its row; the threads' read is still out, so the row
    // the address names is not listed yet - which is no row that left.
    await waitFor(() => expect(rowIds()).toEqual(["ask-a"]));
    expect(address()).toBe("/?item=reply:c1");

    await threads.land([replyRow("c1")]);
    const view = await screen.findByTestId("inbox-reading-view");
    expect(view.getAttribute("data-inbox-reading-row")).toBe("reply:c1");
    expect(address()).toBe("/?item=reply:c1");

    // And its way back is still the one step through the entry the open pushed.
    await user.click(within(view).getByRole("button", { name: "Back to the Inbox list" }));
    await waitFor(() => expect(address()).toBe("/"));
    await user.click(screen.getByRole("button", { name: "History back" }));
    expect(address()).toBe("/agents");
  } finally {
    unmount();
    threads.restore();
    getComment.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below 1280 px clearing the agent filter beside the column keeps a row's way back to one step", async () => {
  const user = userEvent.setup();
  const width = movableReadingPaneWidth(1024);
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox(["/agents", "/?agent=session-1"]);
  const params = () => new URLSearchParams(address().split("?")[1] ?? "");

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    await user.click(shortRow("ask-a"));
    await screen.findByTestId("inbox-reading-view");

    // Widened, the header shows again with the filter's chip. Clearing it pushes an entry, as a
    // link does, that is no row's opening.
    act(() => width.setWidth(1440));
    await screen.findByTestId("inbox-pane");
    await user.click(screen.getByRole("button", { name: /^Filter.*1$/ }));
    const panel = await screen.findByRole("dialog", { name: "Filter" });
    await user.click(within(panel).getByRole("button", { name: /^Remove Asks from .+ filter$/ }));
    await waitFor(() => expect(params().get("agent")).toBeNull());
    expect(params().get("item")).toBe("ask-a");

    // Narrowed again, one press of the view's Inbox control is the list.
    act(() => width.setWidth(1024));
    const view = await screen.findByTestId("inbox-reading-view");
    await user.click(within(view).getByRole("button", { name: "Back to the Inbox list" }));
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    expect(params().get("item")).toBeNull();
    // The browser's Back then undoes the clear: the entry before it is the row the reader
    // opened under the filter, and the view's Inbox control leaves that in one step too.
    await user.click(screen.getByRole("button", { name: "History back" }));
    await waitFor(() => expect(params().get("agent")).toBe("session-1"));
    expect(params().get("item")).toBe("ask-a");
    const reopened = await screen.findByTestId("inbox-reading-view");
    await user.click(within(reopened).getByRole("button", { name: "Back to the Inbox list" }));
    await waitFor(() => expect(address()).toBe("/?agent=session-1"));
    await user.click(screen.getByRole("button", { name: "History back" }));
    expect(address()).toBe("/agents");
  } finally {
    unmount();
    width.restore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

/** Makes the test's document drop the focus from a control taken out of the page as Chromium and
 *  WebKit do, with a `blur` and a `focusout` on it as it goes. happy-dom, as Firefox does, sends
 *  neither. Answers what gives happy-dom its own removal back. */
function blurOnRemoval(): () => void {
  const remove = Node.prototype.removeChild;
  const removal = spyOn(Node.prototype, "removeChild").mockImplementation(function <T extends Node>(
    this: Node,
    child: T
  ): T {
    const focused = document.activeElement;
    if (focused instanceof HTMLElement && child.contains(focused)) focused.blur();
    return remove.call(this, child) as T;
  });
  return () => removal.mockRestore();
}

/** A key pressed with Meta as macOS sends one, ⌘C say: Meta's keydown and the key's, on `target`,
 *  and no keyup, which Chromium and WebKit do not send for a key released while Meta is held. */
function metaKeyDown(target: Element, key: string, code: string): void {
  act(() => {
    target.dispatchEvent(
      new KeyboardEvent("keydown", { bubbles: true, code: "MetaLeft", key: "Meta", metaKey: true })
    );
    target.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, code, key, metaKey: true }));
  });
}

/** A pointer press on `target` as an engine sends one a hand holds for 100 ms: its `pointerdown`
 *  and the focus it moves, onto `focus`, or off what holds it onto the body where `focus` is null;
 *  then its `pointerup` and its `click`, or its `pointercancel` and no click. */
async function pressFor100ms(
  target: Element,
  focus: HTMLElement | null,
  end: "pointercancel" | "pointerup"
): Promise<void> {
  act(() => {
    target.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
    const focused = document.activeElement;
    if (focus !== null) focus.focus();
    else if (focused instanceof HTMLElement) focused.blur();
  });
  await act(() => Bun.sleep(100));
  act(() => {
    target.dispatchEvent(new PointerEvent(end, { bubbles: true }));
    if (end === "pointerup" && target instanceof HTMLElement) target.click();
  });
}

/** Resolves after a task, once a `setTimeout(…, 0)` queued before it has run. */
function afterTask(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, 0);
  return promise;
}

/** The open row's press held while its row is drawn in its reading view (`owedOpenRow`,
 *  `snoozedOpenRow`). */
interface HeldOpenRow {
  /** Lets the press take the open row away, and waits until the reading view shows the next row.
   *  A second call does nothing more. */
  readonly letGo: () => Promise<void>;
  /** What the hand-off parks the focus on for the open row: at 390 px the scroller of its reading
   *  view (`owedOpenRow`, `snoozedOpenRow`), and at 1440 px its own checkbox in the list beside the
   *  column (`snoozedSelectedRow`). */
  readonly mark: HTMLElement;
  /** The row the reading view shows once the open row has gone. */
  readonly next: string;
}

/** The bar's Dismiss of the open row held while its landing is owed (`owedOpenRow`), with the
 *  page's moves. */
interface OwedOpenRow extends HeldOpenRow {
  /** Every focus the page asks for, from before the press (`watchMoves`). */
  readonly focused: readonly FocusMove[];
  /** What the page has scrolled into view since the bar's press, each where it stands
   *  (`placeOf`). */
  readonly scrolled: () => readonly string[];
}

/** What the reader does while the open row's press is held. */
type ViewReader = (user: UserEvent, held: HeldOpenRow) => Promise<void>;

// The selection bar's hand-off over the Inbox's reading view at 390 px, one rule at a time, each
// act of the reader's sent as an engine sends it (`useLastMarkedPlace`'s doc states each rule).
// Below 1280 px with a row open the view stands in the list's place, and the hand-off reads the
// open row alone: the view is that row for where the focus stands (`MarkedList`'s `row`), its
// scroller stands where the row's mark would, and its landing is made on the next row's view's
// scroller.
describe("the selection bar's hand-off over the Inbox reading view at 390 px, by each rule and each kind of the reader's act", () => {
  /** What each case puts back as it ends, last first. */
  const restores: (() => unknown)[] = [];
  afterEach(async () => {
    for (const restore of restores.splice(0).reverse()) await restore();
    disarm();
  });

  /** The middle of three threads opened and marked in its reading view (`markOpenThread`), and
   *  the bar's Dismiss pressed over it with the press's own apply held on the reads it cancels
   *  (`useInboxDismiss`): the bar goes, the row stays drawn in its view, named leaving, and the
   *  bar's hand-off parks the focus on the view's scroller there and owes its landing until
   *  `letGo` lets the apply take the row away. Where `roots` says so, each thread's root is read,
   *  so the view draws the thread's reply box after its scroller in the Tab order
   *  (`serveThreads`). */
  async function owedOpenRow(user: UserEvent, roots = false): Promise<OwedOpenRow> {
    restores.push(movableReadingPaneWidth(390).restore);
    restores.push(serveThreads(roots).restore);
    const moves = watchMoves();
    restores.push(moves.restore);
    const { queryClient, unmount } = renderInbox("/?group=none");
    restores.push(unmount);
    const mark = await markOpenThread(user);
    const apply = Promise.withResolvers<void>();
    const cancel = spyOn(queryClient, "cancelQueries").mockReturnValue(apply.promise);
    restores.push(() => cancel.mockRestore());
    const scrolledBefore = moves.scrolled.length;
    await user.click(screen.getByRole("button", { name: "Dismiss selected threads" }));
    expect(screen.queryByRole("toolbar", { name: "Selected rows" })).toBeNull();
    await waitFor(() => expect(placeOf(document.activeElement)).toBe(placeOf(mark)));
    let released = false;
    const letGo = async () => {
      if (released) return;
      released = true;
      cancel.mockRestore();
      await act(async () => {
        apply.resolve();
        await apply.promise;
      });
      await waitFor(() => expect(viewRow()).toBe("reply:c3"));
    };
    const scrolled = () => moves.scrolled.slice(scrolledBefore).map(placeOf);
    return { focused: moves.focused, letGo, mark, next: "reply:c3", scrolled };
  }

  /** The middle of three asks opened and marked in its reading view, and the bar's Snooze picked
   *  over it with its write held (`snoozeOpenRow`): the bar stays up, saying it is snoozing, and
   *  the row stays drawn in its view, named leaving. `letGo` lets the write land, and the commit
   *  that draws its answer takes the row, its view and the bar away together. */
  async function snoozedOpenRow(user: UserEvent): Promise<HeldOpenRow> {
    restores.push(movableReadingPaneWidth(390).restore);
    const snoozes = serveHeldSnoozes(SNOOZED_ROWS);
    restores.push(snoozes.restore);
    const { unmount } = renderInbox();
    restores.push(unmount);
    const mark = await snoozeOpenRow(user);
    let released = false;
    const letGo = async () => {
      if (released) return;
      released = true;
      await snoozes.land();
      await waitFor(() => expect(viewRow()).toBe("ask-c"));
    };
    return { letGo, mark, next: "ask-c" };
  }

  /** Waits until the reading view shows the row `next` and the focus has landed on that row's own
   *  mark there, and reads it still there a frame and two tasks on. */
  async function landsInView(next: string): Promise<void> {
    await waitFor(() => expect(viewRow()).toBe(next));
    await waitFor(() => expect(placeOf(document.activeElement)).toBe(placeOf(viewMark())));
    await afterFrameAndTasks();
    expect(placeOf(document.activeElement)).toBe(placeOf(viewMark()));
  }

  // Owed, parked: the bar goes while the open row is still drawn in its view. The focus its
  // going dropped onto the body is parked with no scroll on the view's scroller, which stands for
  // the row marked last, and nothing else is focused while the row is drawn.
  test("Owed: the bar gone while the open row is drawn parks the focus on the scroller of that row's view, with no scroll", async () => {
    const user = userEvent.setup();
    const held = await owedOpenRow(user);
    const parkedOn = held.focused.at(-1);
    expect(parkedOn && `${placeOf(parkedOn.target)} ${JSON.stringify(parkedOn.options)}`).toBe(
      `${placeOf(held.mark)} {"preventScroll":true}`
    );
    expect(parkedOn?.target === held.mark).toBe(true);
    const from = held.focused.length;
    await afterFrameAndTasks();
    expect(placeOf(document.activeElement)).toBe(placeOf(held.mark));
    expect(held.focused.length).toBe(from);
    expect(held.scrolled()).toEqual([]);
  });

  // Landed: once the open row has gone and the selection has been handed on, the landing is made
  // on the next row's view's scroller, never in the list the view hides.
  test("Landed: once the open row has gone, the focus lands on the next row's view's scroller, never in the hidden list", async () => {
    const user = userEvent.setup();
    const held = await owedOpenRow(user);
    const focus = recordFocus();
    restores.push(focus.stop);
    await held.letGo();
    await landsInView(held.next);
    expect(focus.landed.filter((place) => place.startsWith("the list"))).toEqual([]);
    expect(held.scrolled()).toEqual([]);
  });

  // Handed on: a move of the page's own, made after the landing was owed, to a control that
  // stays ends the landing unmade: the focus stays where the page put it once the row goes.
  test("Handed on: the page's own move of the focus to a control that stays, while the landing is owed, ends it unmade", async () => {
    const user = userEvent.setup();
    const held = await owedOpenRow(user);
    const stays = screen.getByRole("button", { name: "History back" });
    act(() => stays.focus());
    await held.letGo();
    await afterFrameAndTasks();
    expect(stays).toHaveFocus();
  });

  // The act's end stands: the pointer travels over the list the view hides while the bar's
  // Dismiss of the open row and another is out, so the list keeps drawing both rows
  // (`useMotionHold`). The reader's wheel over the view's scroller is read while the open row is
  // named leaving, so the landing is owed again with that row, the view. Dispatch refuses the Dismiss,
  // which ends the names and puts the rows back: the open row is still listed with the focus in
  // its view, so it did not go, and nothing lands. The landing a refusal with no act before it
  // makes is on that same scroller (`a refused Dismiss of the open row ends its name`, above).
  test("the act's end stands: a wheel over the view's scroller lands nothing if a refused Dismiss keeps the open row and no row is named leaving", async () => {
    const user = userEvent.setup();
    restores.push(movableReadingPaneWidth(390).restore);
    const threads = serveHeldDismiss();
    restores.push(threads.restore);
    const moves = watchMoves();
    restores.push(moves.restore);
    const { unmount } = renderInbox("/?group=none");
    restores.push(unmount);
    const mark = await markTwoThreads(user);
    // The pointer keeps travelling over the hidden list, a move every 100 ms, so the hold never
    // finds it still for the 400 ms that would let it adopt the read it holds back.
    travel();
    const moving = setInterval(travel, 100);
    restores.push(() => clearInterval(moving));
    await user.click(screen.getByRole("button", { name: "Dismiss selected threads" }));
    await waitFor(() => expect(placeOf(document.activeElement)).toBe(placeOf(mark)));
    act(() => {
      mark.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
    });
    await afterFrameAndTasks();
    const from = moves.focused.length;
    await threads.refuse();
    await screen.findByText(/^Could not dismiss 2 threads: /);
    clearInterval(moving);
    rest();
    await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c2", "reply:c3"]));
    await afterFrameAndTasks();
    expect(viewRow()).toBe("reply:c2");
    expect(placeOf(document.activeElement)).toBe(placeOf(mark));
    expect(moves.focused.slice(from).map((move) => placeOf(move.target))).toEqual([]);
  });

  // The open row is a row: a focus anywhere in the view is a focus in the open row. The reader's
  // Shift+Tab takes the focus from the view's scroller onto Dismiss in the view head. When the
  // key is read, the focus is still in the leaving row. The landing is owed again and is made
  // on the next row's view's scroller.
  test("the open row is a row: Shift+Tab from the view's scroller onto the view head's Dismiss leaves the focus in the open row, and the landing is made in the next row's view", async () => {
    const user = userEvent.setup();
    const held = await owedOpenRow(user);
    const dismiss = within(screen.getByTestId("inbox-reading-view")).getByRole("button", {
      name: /^Dismiss/,
    });
    await user.keyboard("{Shift>}{Tab}{/Shift}");
    await act(afterTask);
    expect(dismiss).toHaveFocus();
    const focus = recordFocus();
    restores.push(focus.stop);
    await held.letGo();
    await landsInView(held.next);
    expect(focus.landed.filter((place) => place.startsWith("the list"))).toEqual([]);
  });

  // Cancelled: the reader's own act ends what is owed, and is read once the page has answered it.
  // Where it leaves the focus in the open row - on the view's scroller, or on another control of
  // the view a key moved it to - or on the body because the control it was on went with the view,
  // the landing stays owed, and is made on the next row's view's scroller. The Tab forward is
  // read on a thread whose view draws its reply box after the scroller in the Tab order
  // (`roots`), so the next control of the view is that box.
  const stillOwed: readonly (readonly [string, ViewReader, boolean?])[] = [
    [
      "Tab from the view's scroller onto the next control of the view, a key with its own keyup",
      async (user) => {
        await user.keyboard("{Tab}");
        await act(afterTask);
        expect(placeOf(document.activeElement).startsWith("the view of reply:c2")).toBe(true);
      },
      true,
    ],
    [
      "⌘C on the view's scroller, whose keyup never comes",
      async (_user, held) => {
        metaKeyDown(held.mark, "c", "KeyC");
        await act(afterTask);
      },
    ],
    [
      "a press on the view's scroller that the engine cancels",
      async (_user, held) => {
        await pressFor100ms(held.mark, held.mark, "pointercancel");
        await act(afterTask);
      },
    ],
    [
      "a wheel over the view's scroller",
      async (_user, held) => {
        act(() => {
          held.mark.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
        });
        await act(afterTask);
      },
    ],
    [
      "Tab onto the next control of the view, which then goes with the engine's focusout before the key's keyup (Chromium, WebKit)",
      async (user, held) => {
        await user.keyboard("{Tab>}");
        restores.push(blurOnRemoval());
        await held.letGo();
        expect(document.activeElement).toBe(document.body);
        await user.keyboard("{/Tab}");
      },
    ],
    [
      "Tab onto the next control of the view, which then goes with no focusout before the key's keyup (Firefox)",
      async (user, held) => {
        await user.keyboard("{Tab>}");
        await held.letGo();
        expect(document.activeElement).toBe(document.body);
        await user.keyboard("{/Tab}");
      },
    ],
  ];
  for (const [what, reader, roots = false] of stillOwed) {
    test(`Cancelled: ${what} leaves the focus in the open row, or on the body its control left, so the landing stays owed and is made in the next row's view`, async () => {
      const user = userEvent.setup();
      const held = await owedOpenRow(user, roots);
      await reader(user, held);
      await held.letGo();
      await landsInView(held.next);
    });
  }

  // The same Tab forward where the view draws no control after its scroller: a comment thread whose
  // root the issue's comments do not hold draws no reply box. The Tab takes the focus out of the
  // view - the scroller is its last stop - which is the reader's own doing and no place in the
  // leaving row: it ends what is owed, and the open row's going pulls no focus back.
  test("Cancelled: Tab from the view's scroller with no control after it takes the focus out of the view, ends what is owed, and nothing pulls the focus back once the open row goes", async () => {
    const user = userEvent.setup();
    const held = await owedOpenRow(user);
    await user.keyboard("{Tab}");
    await act(afterTask);
    const moved = document.activeElement;
    expect(placeOf(moved).startsWith("the view of reply:c2")).toBe(false);
    await held.letGo();
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(moved);
  });

  // The same rule's other side: an act that leaves the focus on the body by the reader's own doing
  // - a press on a blank part of the page - ends what is owed, and so does an act whose wait a
  // window blur ended unread: nothing lands once the open row goes.
  const ended: readonly (readonly [string, ViewReader])[] = [
    [
      "a press held 100 ms on a blank part of the page, then its click",
      () => pressFor100ms(document.body, null, "pointerup"),
    ],
    [
      "Tab onto the next control of the view with a window blur before its keyup",
      async (user) => {
        await user.keyboard("{Tab>}");
        act(() => {
          window.dispatchEvent(new Event("blur"));
        });
        await user.keyboard("{/Tab}");
        await act(afterTask);
      },
    ],
  ];
  for (const [what, reader] of ended) {
    test(`Cancelled: ${what} ends what is owed, and nothing lands once the open row goes`, async () => {
      const user = userEvent.setup();
      const held = await owedOpenRow(user);
      await reader(user, held);
      await held.letGo();
      await afterFrameAndTasks();
      await afterFrameAndTasks();
      expect(placeOf(document.activeElement)).toBe("the body");
    });
  }

  // When the act is read: each act is read once the page has answered it, and nothing lands
  // between the act and that read. Here the open row goes before the read is due, which drops the
  // focus onto the body from the control the act left it on: nothing lands until the read, and
  // the read, finding that control gone with the view, makes the landing.
  const readLate: readonly (readonly [string, ViewReader, ViewReader])[] = [
    [
      "Tab is read a task after its own keyup",
      (user) => user.keyboard("{Tab>}"),
      (user) => user.keyboard("{/Tab}"),
    ],
    [
      "a press held 100 ms is read a task after its pointerup, and its click",
      async (_user, held) => {
        act(() => {
          held.mark.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
        });
        await act(() => Bun.sleep(100));
      },
      async () => {
        act(() => {
          document.body.dispatchEvent(new PointerEvent("pointerup", { bubbles: true }));
          document.body.click();
        });
      },
    ],
    [
      "a press the engine cancels is read a task after its pointercancel",
      async (_user, held) => {
        act(() => {
          held.mark.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
        });
      },
      async () => {
        act(() => {
          document.body.dispatchEvent(new PointerEvent("pointercancel", { bubbles: true }));
        });
      },
    ],
    [
      "a press whose mark leaves the page with the engine's focusout is heard at its pointerup on the document (Chromium, WebKit)",
      async (_user, held) => {
        act(() => {
          held.mark.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
        });
        restores.push(blurOnRemoval());
      },
      async () => {
        act(() => {
          viewMark().dispatchEvent(new PointerEvent("pointerup", { bubbles: true }));
        });
      },
    ],
    [
      "a press whose mark leaves the page with no focusout is heard at its pointerup on the document (Firefox)",
      async (_user, held) => {
        act(() => {
          held.mark.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
        });
      },
      async () => {
        act(() => {
          viewMark().dispatchEvent(new PointerEvent("pointerup", { bubbles: true }));
        });
      },
    ],
  ];
  for (const [what, first, answer] of readLate) {
    test(`When the act is read: ${what}, and the open row's going before then lands nothing until it`, async () => {
      const user = userEvent.setup();
      const held = await owedOpenRow(user);
      await first(user, held);
      await held.letGo();
      await afterFrameAndTasks();
      expect(placeOf(document.activeElement)).toBe("the body");
      await answer(user, held);
      await landsInView(held.next);
    });
  }

  // A key pressed with Meta is read a task after its keydown, since macOS sends no keyup for a
  // key released while Meta is held: ⌘C on the view's scroller leaves the focus in the open row,
  // so the landing is owed again and made once the row goes.
  test("When the act is read: ⌘C, whose keyup never comes, is read a task after its keydown, and the landing is made once the open row goes", async () => {
    const user = userEvent.setup();
    const held = await owedOpenRow(user);
    metaKeyDown(held.mark, "c", "KeyC");
    await act(afterTask);
    await held.letGo();
    await landsInView(held.next);
  });

  // A modifier pressed alone is no act: Shift held on the view's scroller ends nothing, so the
  // open row's going while it is held is landed at once, before its keyup.
  test("When the act is read: Shift held alone is no act, and the open row's going while it is held is landed at once", async () => {
    const user = userEvent.setup();
    const held = await owedOpenRow(user);
    await user.keyboard("{Shift>}");
    await held.letGo();
    await waitFor(() => expect(placeOf(document.activeElement)).toBe(placeOf(viewMark())));
    await user.keyboard("{/Shift}");
  });

  // A wheel is read one task after it, once the page has answered it: here the focus leaves the
  // view's scroller for the body in the wheel's own task. The scroller is still in the page, so
  // the reader moved the focus, and nothing is owed. A read during wheel dispatch would find the
  // focus in the open row and owe the landing again.
  test("When the act is read: a wheel is read a task after it, so a focus moved onto the body in its own task ends what is owed", async () => {
    const user = userEvent.setup();
    const held = await owedOpenRow(user);
    act(() => {
      held.mark.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
      held.mark.blur();
    });
    await act(afterTask);
    await held.letGo();
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(placeOf(document.activeElement)).toBe("the body");
  });

  // A window blur ends a press's wait unread: the press ended what was owed, and its pointerup
  // after the blur reads nothing, so the open row's going lands nothing.
  test("When the act is read: a window blur between a press's pointerdown and its pointerup ends the wait unread, and nothing lands once the open row goes", async () => {
    const user = userEvent.setup();
    const held = await owedOpenRow(user);
    act(() => {
      held.mark.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
      window.dispatchEvent(new Event("blur"));
      held.mark.dispatchEvent(new PointerEvent("pointerup", { bubbles: true }));
    });
    await act(afterTask);
    await held.letGo();
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(placeOf(document.activeElement)).toBe("the body");
  });

  // A press on a control the bar's running action holds in a marked row counts as the bar's: the
  // bar's Snooze over the open row holds the row's own Snooze in the view's head while its write
  // is out. One press on it, held 100 ms as a hand holds it, after which the engine leaves the
  // focus on the body, as WebKit does after a click on a button, takes nothing but the hold, and
  // the bar's pick stays the cause: once the write lands and the bar goes with the row, the focus
  // lands on the next row's view's scroller.
  test("a press on the view head's Snooze, which the bar's Snooze holds, counts as the bar's: the focus lands on the next row's view's scroller once the write lands", async () => {
    const user = userEvent.setup();
    const held = await snoozedOpenRow(user);
    const snooze = within(screen.getByTestId("inbox-reading-view")).getByLabelText(
      "Snooze CORE-2: Which format?"
    );
    expect(snooze.getAttribute("aria-disabled")).toBe("true");
    await pressFor100ms(snooze, null, "pointerup");
    expect(document.activeElement).toBe(document.body);
    await held.letGo();
    await landsInView(held.next);
  });

  // Remembered: while the bar is up and nothing is owed, a focus in the open row, which is named
  // leaving, is remembered from the focus events. The bar's Snooze lands, and its answer takes the
  // row, its view and the bar away in one commit, the focus with the view onto the body before the
  // bar's going can read it there: the remembered control has left the page, so the going owes the
  // landing, made on the next row's view's scroller.
  const remembered: readonly (readonly [string, ViewReader])[] = [
    [
      "x on the view's scroller, which unticks the open row",
      async (user, held) => {
        act(() => held.mark.focus());
        await user.keyboard("x");
        expect(hiddenRowMark("ask-b")).not.toBeChecked();
      },
    ],
    [
      "⌘C on the view's scroller, whose keyup never comes",
      async (_user, held) => {
        act(() => held.mark.focus());
        metaKeyDown(held.mark, "c", "KeyC");
        await act(afterTask);
      },
    ],
    [
      "a press on the view's scroller that the engine cancels",
      async (_user, held) => {
        await pressFor100ms(held.mark, held.mark, "pointercancel");
      },
    ],
    [
      "a wheel over the view's scroller while it holds the focus",
      async (_user, held) => {
        act(() => held.mark.focus());
        act(() => {
          held.mark.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
        });
        await act(afterTask);
      },
    ],
    [
      "the view's scroller, holding the focus, taken out of the page with the engine's focusout (Chromium, WebKit)",
      async (_user, held) => {
        act(() => held.mark.focus());
        restores.push(blurOnRemoval());
      },
    ],
    [
      "the view's scroller, holding the focus, taken out of the page with no focusout (Firefox)",
      async (_user, held) => {
        act(() => held.mark.focus());
      },
    ],
    [
      "a window blur with the focus on the view's scroller",
      async (_user, held) => {
        act(() => held.mark.focus());
        act(() => {
          window.dispatchEvent(new Event("blur"));
        });
      },
    ],
  ];
  for (const [what, reader] of remembered) {
    test(`Remembered: ${what} while the bar is up is remembered, and the bar's going with the row owes the landing in the next row's view`, async () => {
      const user = userEvent.setup();
      const held = await snoozedOpenRow(user);
      await reader(user, held);
      expect(screen.getByRole("toolbar", { name: "Selected rows" })).toBeInTheDocument();
      await held.letGo();
      expect(screen.queryByRole("toolbar", { name: "Selected rows" })).toBeNull();
      await landsInView(held.next);
    });
  }

  /** `snoozedOpenRow` at 1440 px, where the column beside the list shows the open row: the middle
   *  of three asks picked in the list, marked by its own checkbox there, and the bar's Snooze
   *  picked over it with its write held. `letGo` lets the write land, and the commit that draws
   *  its answer takes the row and the bar away together. */
  async function snoozedSelectedRow(user: UserEvent): Promise<HeldOpenRow> {
    restores.push(movableReadingPaneWidth(1440).restore);
    const snoozes = serveHeldSnoozes(SNOOZED_ROWS);
    restores.push(snoozes.restore);
    const { unmount } = renderInbox();
    restores.push(unmount);
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c"]));
    await user.click(shortRow("ask-b"));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    const mark = within(shortRow("ask-b")).getByRole("checkbox");
    await user.click(mark);
    await screen.findByText("1 selected");
    await pickIn(user, () => screen.getByLabelText("Snooze selected asks"), "Tomorrow");
    await screen.findByText("Snoozing 1…");
    expect(selectedIds()).toEqual(["ask-b"]);
    let released = false;
    const letGo = async () => {
      if (released) return;
      released = true;
      await snoozes.land();
      await waitFor(() => expect(selectedIds()).toEqual(["ask-c"]));
    };
    return { letGo, mark, next: "ask-c" };
  }

  /** Waits until the column shows the row `next` and the focus has landed on that row's own mark
   *  in the list, and reads it still there a frame and two tasks on: `landsInView` beside the
   *  column. */
  async function landsOnRow(next: string): Promise<void> {
    await waitFor(() => expect(selectedIds()).toEqual([next]));
    await waitFor(() => expect(shortRow(next)).toHaveFocus());
    await afterFrameAndTasks();
    expect(shortRow(next)).toHaveFocus();
    expect(shortRow(next)).toHaveAttribute("aria-current", "true");
  }

  // The two acts above that untick the open row's mark, in the form they take on a mark: the
  // reading view draws none, so there `x` on its scroller unticks the row, and here, at 1440 px,
  // Space and a press held 100 ms untick the row's own checkbox in the list beside the column.
  // The rule is the same: the bar's Snooze lands, its answer takes the row and the bar away in one
  // commit, the remembered control has left the page, and the going owes the landing, made on the
  // next row itself.
  const rememberedOnTheRow: readonly (readonly [string, ViewReader])[] = [
    [
      "Space on the row's own mark in the list beside the column, a key with its own keyup, which unticks it",
      async (user, held) => {
        act(() => held.mark.focus());
        await user.keyboard(" ");
        expect(held.mark).not.toBeChecked();
      },
    ],
    [
      "a press held 100 ms on the row's own mark in the list beside the column, whose click unticks it",
      async (_user, held) => {
        await pressFor100ms(held.mark, held.mark, "pointerup");
        expect(held.mark).not.toBeChecked();
      },
    ],
  ];
  for (const [what, reader] of rememberedOnTheRow) {
    test(`Remembered at 1440 px: ${what} while the bar is up is remembered, and the bar's going with the row owes the landing on the next row itself`, async () => {
      const user = userEvent.setup();
      const held = await snoozedSelectedRow(user);
      await reader(user, held);
      expect(screen.getByRole("toolbar", { name: "Selected rows" })).toBeInTheDocument();
      await held.letGo();
      expect(screen.queryByRole("toolbar", { name: "Selected rows" })).toBeNull();
      await landsOnRow(held.next);
    });
  }
});

// A load below 1280 px that opens a row's reading view hides the list, whose rows' ages are the
// Inbox's first-screen target (`FIRST_SCREEN_TARGETS.inbox`). So the view's own text holds the
// target: the owner that the pane's head names from 768 px, and the strip's title at 390 px, where
// the head stands in the hidden More panel. Chromium reports a text's paint for the box that holds
// the text, and `AskOwnerLink.tsx` says which box holds each owner's text (the `elementTiming` of
// `AskOwnerLink` and of `ThreadOwnerLine`). The credential heading is a target only when requests
// are the sole settled content. Failure lines are never targets. happy-dom lays nothing out and
// reports no paint, so each row names the box Chromium would report, and paints it.

/** The rows a load opens in its reading view, and the owner text the view draws for each. */
const OPENED = {
  "a Reply thread": { item: "reply:c1", owner: "CORE-1" },
  "a document's ask": { item: "ask-d", owner: "CORE · Design notes" },
  "an Agent row": { item: "agent:message-1", owner: "Planner" },
  "an issue's ask": { item: "ask-a", owner: "CORE-1" },
} as const;

/** Serves the rows `OPENED` names, and what each one's pane reads. */
function serveOpenedRows(): () => void {
  const asks = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    // A question on a project document reaches the reader as its project's default assignee.
    issueAsk(
      {
        document: { name: "Design notes", project: "CORE", slug: "design-notes" },
        id: "ask-d",
        issue: undefined,
        issue_key: null,
        question: "Does this design need review?",
      },
      "alice"
    ),
  ];
  const spies: { mockRestore: () => void }[] = [
    spyOn(api, "getInbox").mockResolvedValue(asks),
    mockAskReads(asks),
    mockIssueReads(),
    spyOn(api, "listMyReplies").mockResolvedValue({
      as_of: "2026-10-12T00:00:00Z",
      limit: 200,
      offset: 0,
      rows: [replyRow("c1"), plannerAgentRow()],
      total: 2,
    }),
    mockCommentThreadReads([]),
    // An Agent row's pane reads its session's messages and the live sessions.
    spyOn(api, "listAgentMessages").mockResolvedValue([]),
    spyOn(api, "listAgents").mockResolvedValue([]),
  ];
  return () => {
    for (const spy of spies) spy.mockRestore();
  };
}

/** The element the first-screen watcher samples on a frame: the first visible match of the
 *  Inbox's target (`firstVisibleTarget`). Each element is read with a box inside the window, so
 *  `hidden` and `aria-hidden` decide, as in a browser. */
function watchedTarget(): Element | undefined {
  const box = spyOn(Element.prototype, "getBoundingClientRect").mockReturnValue(
    new DOMRect(0, 0, 100, 20)
  );
  try {
    return firstVisibleTarget(document, FIRST_SCREEN_TARGETS.inbox);
  } finally {
    box.mockRestore();
  }
}

interface FirstScreenLoad {
  mark: Mock<typeof rumMark>;
  paint: (element: Element, renderTime: number) => void;
  queryClient: QueryClient;
}

/** Waits for `ready` on the real clock, then starts the visit and runs `timed` on the held clock.
 *  `asksReadBefore` stands those asks drawn from an earlier read, so the page's first read of the
 *  threads goes out alone (`seedAsksReadBefore`). */
async function onFirstScreenOfLoad<T>(
  key: string,
  route: string,
  ready: (queryClient: QueryClient) => Promise<T>,
  timed: (loaded: T, load: FirstScreenLoad) => Promise<void>,
  { asksReadBefore }: { readonly asksReadBefore?: readonly InboxRow[] } = {}
): Promise<void> {
  // A static import would share the page-lifetime observer across rows.
  const timings: typeof BrowserTimings = await import(`../../lib/browser-timings.ts?${key}`);
  // The Inbox imports the shared module: route its holds to this row's visit in `timings`.
  const hold = spyOn(browserTimings, "holdFirstScreenWithoutContent").mockImplementation(
    timings.holdFirstScreenWithoutContent
  );
  const rum = spyOnRum("navigation");
  const elementTiming = elementTimingObserver();
  const originalURL = location.href;
  const { queryClient, unmount } = renderInbox(route, { asksReadBefore, main: true });
  try {
    const loaded = await ready(queryClient);
    // The held clock starts at 0, so the watcher's bound counts no real time.
    await onFakeClock(async () => {
      try {
        elementTiming.observe("/", timings.observeBrowserTimings);
        timings.startBrowserVisit("/", "/", "inbox", undefined);

        await timed(loaded, {
          mark: rum.mark,
          paint: (element, renderTime) => {
            elementTiming.emit([elementPaint(element, renderTime)]);
          },
          queryClient,
        });
      } finally {
        timings.identifyBrowserUser(undefined);
      }
    });
  } finally {
    unmount();
    hold.mockRestore();
    elementTiming.restore();
    history.replaceState(null, "", originalURL);
    rum.mockRestore();
  }
}

/** The native paint at 300 ms, delivered at 310 ms, is the visit's only first-screen mark. */
async function timesFirstScreenOfLoad(
  key: string,
  route: string,
  drawn: () => Promise<{ painted: Element; target: Element }>,
  options: { readonly asksReadBefore?: readonly InboxRow[] } = {}
): Promise<void> {
  await onFirstScreenOfLoad(
    key,
    route,
    drawn,
    async ({ painted, target }, { mark, paint }) => {
      expect(watchedTarget()).toBe(target);
      await jump(310);
      paint(painted, 300);
      expect(mark.mock.calls).toEqual([
        [TIMING_MARK.firstScreen, { duration_ms: 300, render_source: "element" }],
      ]);
      await jump(PRESS_LIMIT_MS);
      expect(mark).toHaveBeenCalledTimes(1);
    },
    options
  );
}

test.each([
  { pointer: "fine", row: "an issue's ask", width: 1024 },
  { pointer: "fine", row: "a document's ask", width: 1024 },
  { pointer: "coarse", row: "a document's ask", width: 1024 },
  { pointer: "fine", row: "a Reply thread", width: 1024 },
  { pointer: "fine", row: "an Agent row", width: 1024 },
  { pointer: "coarse", row: "an issue's ask", width: 390 },
  { pointer: "coarse", row: "a document's ask", width: 390 },
  { pointer: "coarse", row: "a Reply thread", width: 390 },
  { pointer: "coarse", row: "an Agent row", width: 390 },
] as const)(
  "a load at $width px of $row's reading view times its first screen from the paint of the owner the view draws ($pointer pointer)",
  async ({ pointer, row, width }) => {
    const restoreViewport = width === 390 ? phoneViewport() : () => {};
    const restoreReads = serveOpenedRows();
    try {
      await timesFirstScreenOfLoad(
        `reading-view-${width}-${row}-${pointer}`,
        `/?item=${OPENED[row].item}`,
        async () => {
          const view = await screen.findByTestId("inbox-reading-view");
          // The element that holds the owner's text: the pane's head from 768 px, the strip at
          // 390 px.
          const text = await waitFor(() => {
            const owner = view.querySelector<HTMLElement>(
              width === 390 ? "[data-inbox-reading-title]" : "#inbox-pane > header"
            );
            if (owner === null) throw new Error("the view has drawn no owner");
            return within(owner).getByText(OPENED[row].owner);
          });
          const target = row === "a document's ask" ? text.closest("a") : text;
          const painted = pointer === "coarse" ? text : target;
          if (target === null || painted === null) throw new Error("the owner has no link");
          return { painted, target };
        }
      );
    } finally {
      restoreReads();
      restoreViewport();
    }
  }
);

test.each([
  { threads: "empty", width: 1440 },
  { threads: "empty", width: 390 },
  { threads: "refused", width: 1440 },
] as const)(
  "a load at $width px with only credential content and $threads threads times the heading's native paint",
  async ({ threads, width }) => {
    const restoreViewport =
      width === 390 ? phoneViewport() : movableReadingPaneWidth(width).restore;
    const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
    const listMyReplies = spyOn(api, "listMyReplies");
    if (threads === "refused") {
      listMyReplies.mockRejectedValue(new ApiError(503, { code: "TEST_REFUSED" }));
    } else {
      listMyReplies.mockResolvedValue({
        as_of: "2026-10-12T00:00:00Z",
        limit: 200,
        offset: 0,
        rows: [],
        total: 0,
      });
    }
    const getCredentialCapabilities = spyOn(api, "getCredentialCapabilities").mockResolvedValue({
      dispatch_sign_in: false,
      machine_code_page: false,
    });
    mocks.getCredentialPending.mockResolvedValue({ pending: [secretRequest()] });
    try {
      // A refused thread read beside asks that answered: a cold load reads both in one request, so
      // the refused row starts from asks an earlier read left, and only its thread read goes out.
      await timesFirstScreenOfLoad(
        `credential-requests-${width}-${threads}`,
        "/",
        async () => {
          if (threads === "refused") await screen.findByText("Could not load your replies.");
          await screen.findByRole("heading", { name: "Credential requests" });
          await waitFor(() =>
            expect(screen.queryByRole("status", { name: "Loading your inbox" })).toBeNull()
          );
          const heading = screen.getByRole("heading", { name: "Credential requests" });
          return { painted: heading, target: heading };
        },
        threads === "refused" ? { asksReadBefore: [] } : {}
      );
    } finally {
      getCredentialCapabilities.mockRestore();
      listMyReplies.mockRestore();
      getInbox.mockRestore();
      restoreViewport();
    }
  }
);

test("a listed credential request waits for the thread skeleton to settle, then times a fresh heading paint", async () => {
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const threads = holdThreadsRead();
  const getCredentialCapabilities = spyOn(api, "getCredentialCapabilities").mockResolvedValue({
    dispatch_sign_in: false,
    machine_code_page: false,
  });
  mocks.getCredentialPending.mockResolvedValue({ pending: [secretRequest()] });
  try {
    await onFirstScreenOfLoad(
      "credential-heading-after-skeleton",
      "/",
      async () => {
        const heading = await screen.findByRole("heading", { name: "Credential requests" });
        await screen.findByRole("status", { name: "Loading your inbox" });
        return heading;
      },
      async (earlierHeading, { mark, paint }) => {
        expect(watchedTarget()).toBeUndefined();
        await jump(100);
        paint(earlierHeading, 50);
        expect(mark).not.toHaveBeenCalled();

        await threads.land([]);
        await jump(10);
        expect(screen.queryByRole("status", { name: "Loading your inbox" })).toBeNull();
        const heading = screen.getByRole("heading", { name: "Credential requests" });
        // Chromium reports no paint when an already-painted heading only gains the attribute.
        expect(heading).not.toBe(earlierHeading);
        expect(watchedTarget()).toBe(heading);
        await jump(310);
        paint(heading, 400);
        expect(mark.mock.calls).toEqual([
          [TIMING_MARK.firstScreen, { duration_ms: 400, render_source: "element" }],
        ]);
        await jump(PRESS_LIMIT_MS);
        expect(mark).toHaveBeenCalledTimes(1);
      },
      // The thread skeleton stands beside asks that answered: the asks an earlier read left, with
      // only the first thread read out (`seedAsksReadBefore`).
      { asksReadBefore: [] }
    );
  } finally {
    threads.restore();
    getCredentialCapabilities.mockRestore();
    getInbox.mockRestore();
  }
});

test.each([
  { failure: "asks", text: "Could not load your inbox." },
  { failure: "threads", text: "Could not load your replies." },
  { failure: "credentials", text: "Couldn't load credential requests." },
] as const)(
  "a settled failure-only load showing $text ends without a measured mark, a bound or a late mark",
  async ({ failure, text }) => {
    const row = inboxIssue("ask-a", "CORE-1", "Which approach?");
    const getInbox = spyOn(api, "getInbox");
    if (failure === "asks") {
      getInbox.mockRejectedValue(new ApiError(503, { code: "TEST_REFUSED" }));
    } else {
      getInbox.mockResolvedValue([]);
    }
    const heldThreads = failure === "credentials" ? holdThreadsRead() : undefined;
    const listMyReplies =
      failure === "threads"
        ? spyOn(api, "listMyReplies").mockRejectedValue(new ApiError(503, { code: "TEST_REFUSED" }))
        : undefined;
    if (failure === "credentials") {
      mocks.getCredentialPending.mockRejectedValue(
        new ApiError(503, { code: "AGENT_SECRETS_UNAVAILABLE" })
      );
    }
    try {
      await onFirstScreenOfLoad(
        `failure-only-${failure}`,
        "/",
        async () => {
          await screen.findByText(text);
          if (heldThreads !== undefined) {
            await screen.findByRole("status", { name: "Loading your inbox" });
          }
        },
        async (_loaded, { mark, paint, queryClient }) => {
          if (heldThreads !== undefined) {
            await heldThreads.land([]);
            await jump(10);
          }
          expect(screen.getByText(text)).toBeInTheDocument();
          expect(screen.queryByRole("status", { name: "Loading your inbox" })).toBeNull();
          expect(document.querySelector(FIRST_SCREEN_TARGETS.inbox)).toBeNull();
          expect(watchedTarget()).toBeUndefined();
          expect(mark).not.toHaveBeenCalled();
          await jump(PRESS_LIMIT_MS);
          expect(mark).not.toHaveBeenCalled();

          // A later successful read must not revive the ended first-screen watch.
          act(() => queryClient.setQueryData(inboxQuery().queryKey, [row]));
          await jump(310);
          const target = shortRow("ask-a").querySelector("time");
          if (target === null) throw new Error("the later row has no age");
          expect(watchedTarget()).toBe(target);
          paint(target, PRESS_LIMIT_MS + 300);
          expect(mark).not.toHaveBeenCalled();
        },
        // A refused asks read is the one Inbox read refused, asks and threads together. A thread
        // read that fails or is held beside asks that answered starts from asks an earlier read
        // left, so only the thread read goes out (`seedAsksReadBefore`).
        failure === "asks" ? {} : { asksReadBefore: [] }
      );
    } finally {
      heldThreads?.restore();
      listMyReplies?.mockRestore();
      getInbox.mockRestore();
    }
  }
);

test("a credential failure beside a held thread read keeps watching and times the thread row when it arrives", async () => {
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const threads = holdThreadsRead();
  mocks.getCredentialPending.mockRejectedValue(
    new ApiError(503, { code: "AGENT_SECRETS_UNAVAILABLE" })
  );
  try {
    await onFirstScreenOfLoad(
      "credential-failure-before-thread-content",
      "/",
      async () => {
        await screen.findByText("Couldn't load credential requests.");
        await screen.findByRole("status", { name: "Loading your inbox" });
      },
      async (_loaded, { mark, paint }) => {
        expect(watchedTarget()).toBeUndefined();
        await jump(100);
        expect(mark).not.toHaveBeenCalled();
        await threads.land([replyRow("c1")]);
        await jump(10);
        expect(screen.getByText("Couldn't load credential requests.")).toBeInTheDocument();
        const target = shortRow("reply:c1").querySelector("time");
        if (target === null) throw new Error("the thread row has no age");
        expect(watchedTarget()).toBe(target);
        await jump(310);
        paint(target, 400);
        expect(mark.mock.calls).toEqual([
          [TIMING_MARK.firstScreen, { duration_ms: 400, render_source: "element" }],
        ]);
        await jump(PRESS_LIMIT_MS);
        expect(mark).toHaveBeenCalledTimes(1);
      },
      // The held thread read beside asks that answered: the asks an earlier read left, with only
      // the first thread read out (`seedAsksReadBefore`).
      { asksReadBefore: [] }
    );
  } finally {
    threads.restore();
    getInbox.mockRestore();
  }
});

test.each(["a list row", "an empty state", "an open reading pane"] as const)(
  "credential content supplies no target beside %s",
  async (content) => {
    const row = inboxIssue("ask-a", "CORE-1", "Which approach?");
    const getInbox = spyOn(api, "getInbox").mockResolvedValue(
      content === "an empty state" ? [] : [row]
    );
    const getAsk = mockAskReads([row]);
    const getIssue = mockIssueReads();
    const listMyReplies = spyOn(api, "listMyReplies").mockResolvedValue({
      as_of: "2026-10-12T00:00:00Z",
      limit: 200,
      offset: 0,
      rows: [],
      total: 0,
    });
    const getCredentialCapabilities = spyOn(api, "getCredentialCapabilities").mockResolvedValue({
      dispatch_sign_in: false,
      machine_code_page: false,
    });
    mocks.getCredentialPending.mockResolvedValue({
      pending: [
        secretRequest(
          content === "an empty state"
            ? { expires_at: new Date(Date.now() - 60 * 60 * 1000).toISOString(), state: "expired" }
            : {}
        ),
      ],
    });
    try {
      await timesFirstScreenOfLoad(
        `credential-beside-${content}`,
        {
          "a list row": "/",
          "an empty state": "/",
          "an open reading pane": "/?item=ask-a",
        }[content],
        async () => {
          await screen.findByText("Credential requests");
          let target: Element | null;
          if (content === "an empty state") {
            target = await screen.findByText("Nothing needs you");
          } else if (content === "an open reading pane") {
            const view = await screen.findByTestId("inbox-reading-view");
            target = await waitFor(() => {
              const owner = view.querySelector<HTMLElement>("#inbox-pane > header");
              if (owner === null) throw new Error("the view has drawn no owner");
              return within(owner).getByText("CORE-1");
            });
          } else {
            await waitFor(() => expect(rowIds()).toEqual(["ask-a"]));
            target = shortRow("ask-a").querySelector("time");
          }
          if (target === null) throw new Error("the Inbox content has no timing target");
          expect(screen.getByText("Credential requests")).not.toHaveAttribute("elementtiming");
          return { painted: target, target };
        }
      );
    } finally {
      getCredentialCapabilities.mockRestore();
      listMyReplies.mockRestore();
      getIssue.mockRestore();
      getAsk.mockRestore();
      getInbox.mockRestore();
    }
  }
);

test("credential content supplies no target beside a held row", async () => {
  const user = userEvent.setup();
  // Only a row nobody holds draws Assign to me, whose write holds the row while it is out.
  const row = orphanAsk("ask-a", "CORE-1", "Which approach?");
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([row]);
  const getAsk = mockAskReads([row]);
  const getIssue = mockIssueReads();
  const listMyReplies = spyOn(api, "listMyReplies").mockResolvedValue({
    as_of: "2026-10-12T00:00:00Z",
    limit: 200,
    offset: 0,
    rows: [],
    total: 0,
  });
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const getCredentialCapabilities = spyOn(api, "getCredentialCapabilities").mockResolvedValue({
    dispatch_sign_in: false,
    machine_code_page: false,
  });
  mocks.getCredentialPending.mockResolvedValue({ pending: [secretRequest()] });
  try {
    await onFirstScreenOfLoad(
      "credential-beside-a held row",
      "/?assignee=everyone",
      async (queryClient) => {
        await screen.findByText("Credential requests");
        await waitFor(() => expect(rowIds()).toEqual(["ask-a"]));
        // Everyone: no assignee narrowing, so the row stays listed until the server drops
        // it. The reader's Assign to me from the view's head is still out when it does.
        await user.click(shortRow("ask-a"));
        const view = await screen.findByTestId("inbox-reading-view");
        await user.unhover(shortRow("ask-a"));
        await user.click(within(view).getByRole("button", { name: "Assign CORE-1 to me" }));
        await waitFor(() =>
          expect(patchIssue).toHaveBeenCalledWith("CORE-1", { assignee: "alice" }, keyedAttempt)
        );
        await user.click(within(view).getByRole("button", { name: "Back to the Inbox list" }));
        await waitFor(() =>
          expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument()
        );
        getInbox.mockResolvedValue([]);
        await act(async () => {
          await queryClient.refetchQueries({ queryKey: inboxQuery().queryKey });
        });
        await afterFrameAndTasks();
        expect(rowIds()).toEqual(["ask-a"]);
        const target = shortRow("ask-a").querySelector("time");
        if (target === null) throw new Error("the Inbox content has no timing target");
        return target;
      },
      async (target, { mark, paint }) => {
        expect(screen.getByText("Credential requests")).not.toHaveAttribute("elementtiming");
        expect(watchedTarget()).toBe(target);
        await jump(310);
        paint(target, 300);
        expect(mark.mock.calls).toEqual([
          [TIMING_MARK.firstScreen, { duration_ms: 300, render_source: "element" }],
        ]);
        await jump(PRESS_LIMIT_MS);
        expect(mark).toHaveBeenCalledTimes(1);
        // The write lands, so nothing of it is left out after the row.
        await act(async () => {
          save.resolve(narrowIssueOf(row, "alice"));
          await save.promise;
        });
      }
    );
  } finally {
    getCredentialCapabilities.mockRestore();
    patchIssue.mockRestore();
    listMyReplies.mockRestore();
    getIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});
