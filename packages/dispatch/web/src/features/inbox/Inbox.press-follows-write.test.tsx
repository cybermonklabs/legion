import { beforeAll, expect, spyOn, test } from "bun:test";
import type { Ask, Comment, InboxRow, Issue } from "@legion/contracts";
// biome-ignore lint/style/noRestrictedImports: the Priority row keeps the row hold's bare pointerover and its pointerout with a relatedTarget, which user-event has no form for.
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { afterFrameAndTasks, frameAndTasks } from "../../__tests__/frames";
import {
  expectKept,
  expectNothingActsAtOnce,
  expectReplaced,
  noAnswer,
  refusal,
} from "../../__tests__/kept-page";
import { pickNamed } from "../../__tests__/list-picks";
import { pauseRead, resumeReads } from "../../__tests__/paused-read";
import { keptBeforeReload, reloadWith } from "../../__tests__/reloaded-write";
import { watchScrolls } from "../../__tests__/scroll-box";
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
import { ApiError, answerAskRequest, api, notOfferedYetError } from "../../api/client";
import { inboxQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { replyRow } from "../threads/replies-fixture";
import { SendStoppedError } from "../writes/keyed-write";
import { answerAskInput } from "./answer-ask";
import { heldLanding, SAVED_BEFORE } from "./held-landing-fixture";
import { installInboxApiMocks, issueAsk, mockAskReads } from "./inbox-fixture";
import {
  address,
  inboxIssue,
  mockIssueReads,
  movableReadingPaneWidth,
  narrowIssueOf,
  openSelectionActions,
  PHONE_LAYOUT_WIDTH,
  renderInbox,
  rowIds,
  selectedIds,
  selectionActions,
  setInboxViewport,
  shortRow,
  soon,
  widenToReadingPane,
} from "./inbox-page-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();

function focusedTarget(): string | null {
  const focused = document.activeElement;
  if (focused === null) return null;
  const row = focused.getAttribute("data-inbox-row");
  if (row !== null) return `${row} row`;
  return focused.getAttribute("data-testid") ?? focused.tagName;
}

function landed(): string {
  const { activeElement } = document;
  return activeElement === null || activeElement === document.body
    ? "the page body"
    : "a control of the page";
}

async function priorityOfTheOpenItem(user: UserEvent): Promise<HTMLElement> {
  await screen.findByTestId("inbox-pane");
  const more = screen.queryByRole("button", { name: "More" });
  if (more !== null) await user.click(more);
  return await screen.findByRole("button", { name: pickNamed("Priority of CORE-1") });
}

async function stopped(attempt: {
  readonly promise: Promise<unknown>;
  readonly reject: (reason: unknown) => void;
}): Promise<void> {
  attempt.reject(new SendStoppedError());
  await attempt.promise.catch(() => undefined);
}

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

async function menuItemFromKeys(user: UserEvent, pane: HTMLElement, item: string): Promise<void> {
  const more = within(pane).getByRole("button", { name: "More actions" });
  act(() => more.focus());
  await user.keyboard("{Enter}");
  const action = await screen.findByRole("menuitem", { name: item });
  act(() => action.focus());
  await user.keyboard("{Enter}");
}

async function writeAnswer(user: UserEvent, pane: HTMLElement, words: string): Promise<void> {
  await user.click(within(pane).getByLabelText("Your answer"));
  await user.paste(words);
}

type MayTakeKind =
  | "Assign to me"
  | "Retry of a refused Assign to me"
  | "hand-on from the card's menu"
  | "decline"
  | "Snooze"
  | "Answer";

type KeptForWordsKind =
  | "question back"
  | "question back from the card's `b`"
  | "Retry of a refused question back";

interface MayTake {
  readonly asks: readonly InboxRow[];
  readonly after: () => readonly InboxRow[];
  readonly route: string;
  readonly press: (user: UserEvent, pane: HTMLElement) => Promise<void>;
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
        const bob = await within(picker).findByRole("option", { name: /^bob\b/ });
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
    const later = inboxIssue("ask-later", "CORE-3", "Already snoozed", { snoozed_until: soon() });
    const saved = Promise.withResolvers<AskSnoozeMark>();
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

async function mayHaveBeenMade(
  take: MayTake,
  check: (pressed: Element | null) => void,
  beforeLanding?: (pressed: Element) => Promise<void>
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
    if (pressed === null) throw new Error("the pressed control has no focus");
    await beforeLanding?.(pressed);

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

test.each([
  ...(Object.keys(MAY_TAKES) as MayTakeKind[]).map((kind) => [kind, false] as const),
  ["decline", true] as const,
])(
  "the reader's own %s from the reading column that may have been made hands the focus to the next pane without scrolling when a later read takes its row (scrolled away: %j)",
  async (kind, scrolledAway) => {
    const scrolls: unknown[] = [];
    let stopWatching = () => {};
    const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
    let restorePressedBox = () => {};
    try {
      await mayHaveBeenMade(
        MAY_TAKES[kind](),
        () => {
          expect({
            focused: focusedTarget(),
            selected: selectedIds(),
          }).toEqual({ focused: "inbox-pane-scroller", selected: ["ask-b"] });
          expect(scrolls).toEqual([]);
        },
        async (pressed) => {
          if (scrolledAway) {
            const pressedBox = spyOn(pressed, "getBoundingClientRect").mockReturnValue(
              new DOMRect(0, -900, 100, 40)
            );
            restorePressedBox = () => pressedBox.mockRestore();
            Object.defineProperty(window, "scrollY", {
              configurable: true,
              value: 900,
              writable: true,
            });
            act(() => void document.dispatchEvent(new Event("scroll")));
            await afterFrameAndTasks();
            expect(pressed).toHaveFocus();
          }
          stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
        }
      );
    } finally {
      stopWatching();
      restorePressedBox();
      if (scrollY === undefined) Reflect.deleteProperty(window, "scrollY");
      else Object.defineProperty(window, "scrollY", scrollY);
    }
  }
);

test.each(Object.keys(KEPT_FOR_WORDS) as KeptForWordsKind[])(
  "guard: the reader's own %s from the reading column that may have been made keeps its question in the column for its words when a later read takes its row, and the focus where it was",
  async (kind) => {
    await mayHaveBeenMade(KEPT_FOR_WORDS[kind](), (pressed) => {
      expect(within(screen.getByTestId("inbox-pane")).getByText("Which approach?")).toBeTruthy();
      expect(document.activeElement).toBe(pressed);
    });
  }
);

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

test("a Priority pick keeps the focus, and the page, when the read after it gets no answer", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const x = inboxIssue("ask-a", "CORE-1", "Which approach?", { priority: 1 });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([x]);
  const getAsk = mockAskReads([x]);
  const getIssue = mockIssueReads();
  const patch = answerIssuePatches().mockResolvedValue({
    ...narrowIssueOf(x, "alice"),
    priority: 2,
  });
  const stopFixup = emulateChromiumFocusFixup();
  const { unmount } = renderInbox("/");
  try {
    const pane = await screen.findByTestId("inbox-pane");
    const priority = within(pane).getByRole("button", { name: pickNamed("Priority of CORE-1") });
    act(() => priority.focus());
    getInbox.mockRejectedValue(noAnswer());
    await user.keyboard("{Enter}");
    await user.keyboard("P2");
    await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
    await screen.findByText("Could not refresh your inbox. Showing what was last loaded.");
    await afterFrameAndTasks();
    expectKept("your inbox", priority, "Priority");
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

for (const [width, widen] of [
  ["the phone layout", () => setInboxViewport({ width: PHONE_LAYOUT_WIDTH })],
  ["the page with its reading pane", widenToReadingPane],
] as const) {
  test.each([
    ["the next read answers", false],
    ["another person then takes the open question away", true],
  ])(
    `on ${width}, the Inbox's error leaves the focus in the page when %s`,
    async (_how, removed) => {
      const user = userEvent.setup();
      const narrow = widen();
      const x = inboxIssue("ask-a", "CORE-1", "Which approach?", { priority: 1 });
      const y = inboxIssue("ask-b", "CORE-2", "Which format?");
      const getInbox = spyOn(api, "getInbox").mockResolvedValue([x, y]);
      const getAsk = mockAskReads([x, y]);
      const getIssue = mockIssueReads();
      const patch = answerIssuePatches().mockResolvedValue({
        ...narrowIssueOf(x, "alice"),
        priority: 2,
      });
      const stopFixup = emulateChromiumFocusFixup();
      const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
      const { unmount } = renderInbox("/?item=ask-a", { client, main: true });
      try {
        const priority = await priorityOfTheOpenItem(user);
        act(() => priority.focus());
        getInbox.mockRejectedValue(refusal());
        await user.keyboard("{Enter}");
        await user.keyboard("P2");
        await screen.findByText("Could not load your inbox.");
        await afterFrameAndTasks();
        expectReplaced("Could not load your inbox.");

        getInbox.mockResolvedValue(removed ? [y] : [x, y]);
        await act(async () => client.refetchQueries({ queryKey: inboxQuery().queryKey }));
        for (const _ of [0, 1, 2]) await afterFrameAndTasks();
        expect(screen.queryByText("Could not load your inbox.")).toBeNull();
        expectNothingActsAtOnce();
        expect(screen.getByRole("main").contains(document.activeElement)).toBe(true);
      } finally {
        unmount();
        client.clear();
        stopFixup();
        narrow();
        patch.mockRestore();
        getIssue.mockRestore();
        getAsk.mockRestore();
        getInbox.mockRestore();
      }
    }
  );

  test.each([
    ["the next read answers", false, "a control of the page"],
    ["another person takes the thread away with it", true, "the page body"],
  ])(
    `on ${width}, an open thread's own error leaves the focus on the right place when %s`,
    async (_how, removed, expected) => {
      const user = userEvent.setup();
      const narrow = widen();
      const rows = [
        replyRow("c1"),
        replyRow("c5", { subject: "Middle" }),
        replyRow("c9", { subject: "Last" }),
      ];
      let served = rows;
      let refused = false;
      const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
      const getReplies = spyOn(api, "listMyReplies").mockImplementation(async () => ({
        as_of: "2026-10-12T02:00:00Z",
        limit: 200,
        offset: 0,
        rows: served,
        total: served.length,
      }));
      const getIssue = mockIssueReads();
      const getComment = spyOn(api, "getComment").mockImplementation(async (id) => {
        if (refused && id === "c1") throw refusal();
        return { comment: { ...postedComment("CORE-1", "", `Words of ${id}`), id }, replies: [] };
      });
      const sent = answerIssueComments().mockImplementation(async () => {
        refused = true;
        return postedComment("CORE-1", "", "On it.");
      });
      const stopFixup = emulateChromiumFocusFixup();
      const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
      const { unmount } = renderInbox("/?item=reply:c1", { client, main: true });
      const reread = (part: string) =>
        act(async () => {
          await client.refetchQueries({
            predicate: ({ queryKey }) => JSON.stringify(queryKey).includes(part),
          });
          for (const _ of [0, 1, 2]) await frameAndTasks();
        });
      try {
        await screen.findByText("Words of c1");
        const box = screen.getByRole("textbox", { name: /repl/i });
        act(() => box.focus());
        await user.keyboard("On it.");
        await user.keyboard("{Control>}{Enter}{/Control}");
        await waitFor(() => expect(sent).toHaveBeenCalledTimes(1));
        await reread("c1");
        await screen.findByText("Could not load this thread.");
        expectReplaced("Could not load this thread.");

        if (removed) {
          served = rows.slice(1);
          await reread("repl");
        } else {
          refused = false;
          await reread("c1");
        }
        expect(screen.queryByText("Could not load this thread.")).toBeNull();
        expect(landed()).toBe(expected);
      } finally {
        unmount();
        client.clear();
        stopFixup();
        narrow();
        for (const mock of [sent, getReplies, getComment, getIssue, getInbox]) mock.mockRestore();
      }
    }
  );
}

for (const [turn, from, to] of [
  ["narrows to the phone layout", 1440, PHONE_LAYOUT_WIDTH],
  ["widens to the columns", PHONE_LAYOUT_WIDTH, 1440],
] as const) {
  for (const moment of ["before the refusal", "while Retry reads"] as const) {
    test(`a window that ${turn} ${moment} leaves a pick's focus on the Inbox error's Retry, and then on the page`, async () => {
      const user = userEvent.setup();
      const width = movableReadingPaneWidth(from);
      const turnAt = async (now: typeof moment) => {
        if (now !== moment) return;
        act(() => width.setWidth(to));
        await afterFrameAndTasks();
      };
      const x = inboxIssue("ask-a", "CORE-1", "Which approach?", { priority: 1 });
      const getInbox = spyOn(api, "getInbox").mockResolvedValue([x]);
      const getAsk = mockAskReads([x]);
      const getIssue = mockIssueReads();
      const patch = answerIssuePatches().mockResolvedValue({
        ...narrowIssueOf(x, "alice"),
        priority: 2,
      });
      const stopFixup = emulateChromiumFocusFixup();
      const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
      const { unmount } = renderInbox("/?item=ask-a", { client, main: true });
      try {
        const priority = await priorityOfTheOpenItem(user);
        act(() => priority.focus());
        const read = Promise.withResolvers<InboxRow[]>();
        getInbox.mockReturnValue(read.promise);
        await user.keyboard("{Enter}");
        await user.keyboard("P2");
        await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
        await turnAt("before the refusal");
        await act(async () => read.reject(notOfferedYetError()));
        await screen.findByText("Could not load your inbox.");
        await afterFrameAndTasks();
        expectReplaced("Could not load your inbox.", { again: true });

        const again = Promise.withResolvers<InboxRow[]>();
        getInbox.mockReturnValue(again.promise);
        await user.keyboard("{Enter}");
        await screen.findByRole("button", { name: "Retrying…" });
        await turnAt("while Retry reads");
        expect(document.activeElement?.textContent).toBe("Retrying…");
        await act(async () => again.resolve([x]));
        for (const _ of [0, 1, 2]) await afterFrameAndTasks();
        expect(screen.queryByText("Could not load your inbox.")).toBeNull();
        expect(landed()).toBe("a control of the page");
      } finally {
        unmount();
        client.clear();
        stopFixup();
        width.restore();
        for (const mock of [patch, getIssue, getAsk, getInbox]) mock.mockRestore();
      }
    });
  }
}

test("a Priority pick hands the focus to the place of the Inbox's error when Dispatch refuses the read after it", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const x = inboxIssue("ask-a", "CORE-1", "Which approach?", { priority: 1 });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([x]);
  const getAsk = mockAskReads([x]);
  const getIssue = mockIssueReads();
  const patch = answerIssuePatches().mockResolvedValue({
    ...narrowIssueOf(x, "alice"),
    priority: 2,
  });
  const stopFixup = emulateChromiumFocusFixup();
  const { unmount } = renderInbox("/", {
    client: new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } }),
    main: true,
  });
  try {
    const pane = await screen.findByTestId("inbox-pane");
    const priority = within(pane).getByRole("button", { name: pickNamed("Priority of CORE-1") });
    act(() => priority.focus());
    getInbox.mockRejectedValue(refusal());
    await user.keyboard("{Enter}");
    await user.keyboard("P2");
    await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
    await screen.findByText("Could not load your inbox.");
    await afterFrameAndTasks();
    expectReplaced("Could not load your inbox.");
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

type Landed = <T>(answer: T) => Promise<T>;

interface RereadWrite {
  readonly stored?: Partial<InboxRow>;
  readonly press: (user: UserEvent, host: HTMLElement) => Promise<void>;
  readonly write: (landed: Landed, ask: InboxRow) => { readonly mockRestore: () => void };
}

const SHIP_OR_HOLD = { options: [{ label: "Ship" }, { label: "Hold" }] };

async function pressFromKeys(user: UserEvent, control: HTMLElement): Promise<void> {
  act(() => control.focus());
  await user.keyboard("{Enter}");
}

const answers = (landed: Landed, ask: InboxRow) =>
  answerAskAnswers().mockImplementation(() =>
    landed({
      ...ask,
      answer: { at: "2026-09-11T03:00:00Z", selected: ["Ship"], text: null, user: "alice" },
      state: "answered",
    })
  );

const questionsBack = (landed: Landed, ask: InboxRow) =>
  answerIssueComments().mockImplementation((key, { body }) =>
    landed(postedComment(key, ask.id, body ?? ""))
  );

const snoozes = (landed: Landed) =>
  answerAskSnoozes().mockImplementation((_id, { snoozed_until }) => landed({ snoozed_until }));

const REREAD_WRITES = {
  Answer: {
    press: async (user, host) => {
      await user.click(await within(host).findByRole("radio", { name: /^Ship/ }));
      await pressFromKeys(user, within(host).getByRole("button", { name: "Answer" }));
    },
    stored: SHIP_OR_HOLD,
    write: answers,
  },
  "Answer, sent from its box": {
    press: async (user, host) => {
      await user.click(await within(host).findByRole("radio", { name: /^Ship/ }));
      await writeAnswer(user, host, "After the freeze.");
      await user.keyboard("{Control>}{Enter}{/Control}");
    },
    stored: SHIP_OR_HOLD,
    write: answers,
  },
  "Ask back": {
    press: async (user, host) => {
      await user.click(await within(host).findByLabelText("Ask a question back"));
      await user.paste("Which freeze?");
      await pressFromKeys(user, within(host).getByRole("button", { name: "Ask back" }));
    },
    stored: SHIP_OR_HOLD,
    write: questionsBack,
  },
  "Ask back, sent from its box": {
    press: async (user, host) => {
      await user.click(await within(host).findByLabelText("Ask a question back"));
      await user.paste("Which freeze?");
      await user.keyboard("{Control>}{Enter}{/Control}");
    },
    stored: SHIP_OR_HOLD,
    write: questionsBack,
  },
  "Ask back instead": {
    press: async (user, host) => {
      await writeAnswer(user, host, "Ship what, exactly?");
      await user.click(within(host).getByRole("button", { name: "Answer" }));
      await pressFromKeys(
        user,
        await within(host).findByRole("button", { name: "Ask back instead" })
      );
    },
    write: questionsBack,
  },
  Snooze: {
    press: async (user, host) => {
      await pressFromKeys(user, within(host).getByLabelText("Snooze CORE-1: Which approach?"));
      await user.keyboard("tom{Enter}");
    },
    write: snoozes,
  },
  "Save answer": {
    press: async (user, host) => {
      await pressFromKeys(user, await within(host).findByRole("button", { name: "Change answer" }));
      await user.click(await within(host).findByLabelText("Your answer"));
      await user.keyboard("{End} Hold the rest.");
      await pressFromKeys(user, within(host).getByRole("button", { name: "Save answer" }));
    },
    stored: {
      answer: { at: "2026-09-11T02:00:00Z", selected: [], text: "Ship it.", user: "alice" },
      state: "answered",
    },
    write: answers,
  },
  "Un-snooze": {
    press: (user, host) =>
      pressFromKeys(
        user,
        within(host).getByRole("button", { name: "Un-snooze CORE-1: Which approach?" })
      ),
    stored: { snoozed_until: soon() },
    write: (landed) => answerAskUnsnoozes().mockImplementation(() => landed(undefined)),
  },
  "the bar's Snooze": {
    press: async (user) => {
      act(() => shortRow("ask-a").focus());
      await user.keyboard("x");
      await screen.findByText("1 selected");
      const bar = await selectionActions(user, "Snooze selected asks");
      await pressFromKeys(user, bar.getByLabelText("Snooze selected asks"));
      await user.keyboard("tom{Enter}");
    },
    write: snoozes,
  },
  Decline: {
    press: async (user, host) => {
      await menuItemFromKeys(user, host, "Decline to answer");
      const dialog = await screen.findByRole("dialog", { name: "Decline to answer" });
      await pressFromKeys(user, within(dialog).getByRole("button", { name: "Decline to answer" }));
    },
    write: (landed, ask) =>
      answerAskDeclines().mockImplementation(() => landed({ ...ask, state: "resolved" })),
  },
  "Hand this question to": {
    press: async (user, host) => {
      await menuItemFromKeys(user, host, "Hand this question to…");
      const picker = await screen.findByRole("dialog", { name: "Hand this question to" });
      await pressFromKeys(user, await within(picker).findByRole("option", { name: /^bob\b/ }));
    },
    write: (landed, ask) =>
      answerAskHandOns().mockImplementation((_id, { asked_of }) => landed({ ...ask, asked_of })),
  },
  "Assign to me": {
    press: (user, host) =>
      pressFromKeys(user, within(host).getByRole("button", { name: "Assign CORE-1 to me" })),
    stored: { issue: { assignee: null, key: "CORE-1", title: "Nobody's issue" } },
    write: (landed, ask) =>
      answerIssuePatches().mockImplementation(() => landed(narrowIssueOf(ask, "alice"))),
  },
} satisfies Record<string, RereadWrite>;

const INBOX_LAYOUTS = {
  "a card of the drawer's list": 1024,
  "the reading column": 1440,
  "the reading view": PHONE_LAYOUT_WIDTH,
} as const;

test.each([
  ["Answer", "the reading column", "answered"],
  ["Answer", "the reading column", "saved before"],
  ["Answer", "the reading view", "answered"],
  ["Answer", "a card of the drawer's list", "answered"],
  ["Answer, sent from its box", "the reading column", "answered"],
  ["Answer, sent from its box", "the reading view", "answered"],
  ["Answer, sent from its box", "a card of the drawer's list", "answered"],
  ["Ask back", "the reading column", "answered"],
  ["Ask back", "the reading column", "saved before"],
  ["Ask back", "the reading view", "answered"],
  ["Ask back", "a card of the drawer's list", "answered"],
  ["Ask back, sent from its box", "the reading column", "answered"],
  ["Ask back, sent from its box", "the reading view", "answered"],
  ["Ask back, sent from its box", "a card of the drawer's list", "answered"],
  ["Ask back instead", "the reading column", "answered"],
  ["Ask back instead", "the reading view", "answered"],
  ["Ask back instead", "a card of the drawer's list", "answered"],
  ["Snooze", "the reading column", "answered"],
  ["Snooze", "the reading column", "saved before"],
  ["Snooze", "the reading view", "answered"],
  ["Snooze", "a card of the drawer's list", "answered"],
  ["Un-snooze", "the reading column", "answered"],
  ["Un-snooze", "the reading view", "answered"],
  ["Save answer", "the reading column", "answered"],
  ["Save answer", "the reading view", "answered"],
  ["the bar's Snooze", "the reading column", "answered"],
  ["the bar's Snooze", "the reading view", "answered"],
  ["the bar's Snooze", "a card of the drawer's list", "answered"],
  ["Decline", "the reading column", "answered"],
  ["Decline", "the reading view", "answered"],
  ["Hand this question to", "the reading column", "answered"],
  ["Hand this question to", "the reading view", "answered"],
  ["Assign to me", "the reading column", "answered"],
  ["Assign to me", "the reading view", "answered"],
] as const)(
  "%s in %s, %s, hands the focus to the place of the Inbox's error when Dispatch refuses the read after it",
  async (control, layout, end) => {
    const user = userEvent.setup();
    const restoreWidth = setInboxViewport({ width: INBOX_LAYOUTS[layout] });
    const { press, stored, write }: RereadWrite = REREAD_WRITES[control];
    const x = issueAsk(stored, null);
    const y = inboxIssue("ask-b", "CORE-2", "Which format?");
    const getInbox = spyOn(api, "getInbox").mockResolvedValue([x, y]);
    const getAsk = mockAskReads([x, y]);
    const getIssue = mockIssueReads();
    const people = spyOn(api, "listUsers").mockResolvedValue([
      { login: "alice" },
      { login: "bob" },
    ]);
    const reread = Promise.withResolvers<InboxRow[]>();
    const landing = heldLanding(
      () => getInbox.mockReturnValue(reread.promise),
      end === "saved before" ? SAVED_BEFORE : undefined
    );
    const sent = write(landing.answer, x);
    const stopFixup = emulateChromiumFocusFixup();
    const drawer = layout === "a card of the drawer's list";
    const { unmount } = renderInbox(drawer ? "/" : "/?item=ask-a&assignee=everyone", {
      client: new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } }),
      main: true,
      pane: !drawer,
    });
    try {
      const host = drawer
        ? (await screen.findByTestId("ask-ask-a")).closest<HTMLElement>("[data-inbox-row]")
        : await screen.findByTestId(
            layout === "the reading view" ? "inbox-reading-view" : "inbox-pane"
          );
      if (host === null) throw new Error("ask-a stands in no row");
      await press(user, host);
      await landing.land();
      await act(async () => {
        reread.reject(refusal());
        await reread.promise.catch(() => undefined);
      });
      await screen.findByText("Could not load your inbox.");
      await afterFrameAndTasks();
      expectReplaced("Could not load your inbox.");
    } finally {
      unmount();
      stopFixup();
      restoreWidth();
      sent.mockRestore();
      people.mockRestore();
      getIssue.mockRestore();
      getAsk.mockRestore();
      getInbox.mockRestore();
    }
  }
);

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

const ASKS_BACK: Record<
  string,
  (
    user: UserEvent,
    pane: HTMLElement,
    createComment: ReturnType<typeof answerIssueComments>
  ) => Promise<void>
> = {
  "Ask back instead": async (user, pane) => {
    await user.click(within(pane).getByRole("button", { name: "Answer" }));
    const askBack = await within(pane).findByRole("button", { name: "Ask back instead" });
    act(() => askBack.focus());
    await user.keyboard("{Enter}");
  },
  "Retry of a refused Ask back instead, with a second press on the button beside it,": async (
    user,
    pane,
    createComment
  ) => {
    createComment.mockRejectedValueOnce(new ApiError(403, { error: "Refused." }));
    await ASKS_BACK["Ask back instead"]?.(user, pane, createComment);
    const refused = await within(pane).findByRole("alert");
    const retry = within(refused).getByRole("button", { name: "Retry" });
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(2));
    await afterFrameAndTasks();
    expect(within(pane).getByRole("button", { name: "Answer with it anyway" })).toHaveFocus();
    await user.keyboard("{Enter}{Control>}{Enter}{/Control}");
    expect(createComment).toHaveBeenCalledTimes(2);
  },
  "`b` on Ask back instead": async (user, pane) => {
    await user.click(within(pane).getByRole("button", { name: "Answer" }));
    const askBack = await within(pane).findByRole("button", { name: "Ask back instead" });
    act(() => askBack.focus());
    await user.keyboard("b");
  },
  "`b` in More actions": async (user, pane) => {
    const more = within(pane).getByRole("button", { name: "More actions" });
    act(() => more.focus());
    await user.keyboard("{Enter}");
    await screen.findByRole("menuitem", { name: /^Ask back/ });
    await user.keyboard("b");
  },
};

test.each([
  ["Ask back instead", 1024],
  ["Ask back instead", 1440],
  ["Retry of a refused Ask back instead, with a second press on the button beside it,", 1024],
  ["Retry of a refused Ask back instead, with a second press on the button beside it,", 1440],
  ["`b` on Ask back instead", 1024],
  ["`b` on Ask back instead", 1440],
  ["`b` in More actions", 1024],
  ["`b` in More actions", 1440],
])(
  "%s at %i px hands the focus to the next question once the read after it takes the question away",
  async (way, width) => {
    const user = userEvent.setup();
    const restoreWidth = setInboxViewport({ width });
    const x = inboxIssue("ask-a", "CORE-1", "Which approach?");
    const y = inboxIssue("ask-b", "CORE-2", "Which format?");
    const sent = Promise.withResolvers<Comment>();
    const createComment = answerIssueComments().mockReturnValue(sent.promise);
    const getAsk = mockAskReads([x, y]);
    const reread = Promise.withResolvers<InboxRow[]>();
    const getInbox = spyOn(api, "getInbox").mockResolvedValue([x, y]);
    const getIssue = mockIssueReads();
    const stopFixup = emulateChromiumFocusFixup();
    const { unmount } = renderInbox("/?item=ask-a", { main: true });
    try {
      const pane = await screen.findByTestId("inbox-pane");
      await writeAnswer(user, pane, "Ship what, exactly?");
      await ASKS_BACK[way]?.(user, pane, createComment);
      await waitFor(() => expect(createComment).toHaveBeenCalled());
      await afterFrameAndTasks();
      getInbox.mockReturnValue(reread.promise);
      await act(async () => {
        sent.resolve(postedComment("CORE-1", "ask-a", "Ship what, exactly?"));
        await sent.promise;
      });
      await afterFrameAndTasks();
      expect(document.activeElement).not.toBe(document.body);

      await act(async () => reread.resolve([y]));
      await waitFor(() => expect(address()).toBe("/?item=ask-b"));
      await afterFrameAndTasks();
      expect(focusedTarget()).toBe("inbox-pane-scroller");
    } finally {
      await act(async () => reread.resolve([y]));
      unmount();
      stopFixup();
      restoreWidth();
      getIssue.mockRestore();
      getAsk.mockRestore();
      getInbox.mockRestore();
      createComment.mockRestore();
    }
  }
);

test("a question back hands the focus on when an earlier read of the Inbox was paused at its landing", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const x = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const y = inboxIssue("ask-b", "CORE-2", "Which format?");
  const createComment = answerIssueComments().mockResolvedValue(
    postedComment("CORE-1", "ask-a", "Can we wait for the freeze?")
  );
  const getAsk = mockAskReads([x, y]);
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([x, y]);
  const getIssue = mockIssueReads();
  const client = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const stopFixup = emulateChromiumFocusFixup();
  const { unmount } = renderInbox("/", { client, main: true });
  try {
    const pane = await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    await writeAnswer(user, pane, "Can we wait for the freeze?");
    act(() => within(pane).getByRole("button", { name: "Answer" }).focus());
    await pauseRead(client, inboxQuery().queryKey);
    getInbox.mockResolvedValue([y]);
    await user.keyboard("b");
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(document.activeElement).not.toBe(document.body);

    resumeReads();
    await waitFor(() => expect(rowIds()).toEqual(["ask-b"]));
    await afterFrameAndTasks();
    expect({ focused: focusedTarget(), selected: selectedIds() }).toEqual({
      focused: "inbox-pane-scroller",
      selected: ["ask-b"],
    });
  } finally {
    resumeReads();
    unmount();
    client.clear();
    stopFixup();
    narrow();
    getIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    createComment.mockRestore();
  }
});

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
  const restoreWidth = setInboxViewport({ width: PHONE_LAYOUT_WIDTH });
  const { unmount } = renderInbox("/", { main: true });
  try {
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
    restoreWidth();
    stopFixup();
    getIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    createComment.mockRestore();
  }
});

test("below the column's width, the bar's Snooze of the open row that may have been made hands the reading view on to the next row when a later read takes it", async () => {
  const user = userEvent.setup();
  const restoreWidth = setInboxViewport({ width: PHONE_LAYOUT_WIDTH });
  const x = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const y = inboxIssue("ask-b", "CORE-2", "Which format?");
  const later = inboxIssue("ask-later", "CORE-3", "Already snoozed", { snoozed_until: soon() });
  let served = [x, y, later];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => [...served]);
  const getAsk = mockAskReads([x, y, later]);
  const getIssue = mockIssueReads();
  const saved = Promise.withResolvers<AskSnoozeMark>();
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
    const picker = (await openSelectionActions(user)).getByLabelText("Snooze selected asks");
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

test("guard: below the column's width, a changed answer's Save that lands after a live read took its row brings the list back saying the row left", async () => {
  const user = userEvent.setup();
  const restoreWidth = setInboxViewport({ width: PHONE_LAYOUT_WIDTH });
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
