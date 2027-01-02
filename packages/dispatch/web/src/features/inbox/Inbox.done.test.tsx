import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import type {
  AnswerAskInput,
  Ask,
  AskAnswer,
  AskRead,
  Comment,
  DisplayTree,
  IssueDetails,
  MyAgreementsResponse,
  MyAnswerRow,
  MyAnswersResponse,
  MyRepliesResponse,
  MyReplyRow,
} from "@legion/contracts";
import { MAX_ISSUE_LABELS } from "@legion/contracts/dispatch-api-constants";
import type { MarkV2 } from "@legion/contracts/dispatch-api-v2";
import { onlineManager, QueryClient, type QueryKey } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: Back must change the query without moving the pointer resting over the row, which user-event's click would move.
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { displayTree } from "../../__tests__/display-trees";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { pressWithoutConnection } from "../../__tests__/held-press";
import { pressEachControlAtItsOwnPlace } from "../../__tests__/press-places";
import { type WatchedScroll, watchScrolls } from "../../__tests__/scroll-box";
import {
  answerAgreements,
  answerAskAnswers,
  answerInboxDismisses,
  answerIssueComments,
  answerRoute,
  answerThreadReads,
} from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import { dismissedThreadsQuery, myAgreementsKey, myAnswersQuery } from "../../api/queries";
import { pressMadeIn } from "../../components/focus-place";
import { appKeymap } from "../../hooks/keymap";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildDispatchReference, type DispatchReferenceRoute } from "../refs/routes";
import { agentRow, replyRow } from "../threads/replies-fixture";
import { writesOf } from "../writes/useWrites";
import { threadMark } from "./dismiss-fixture";
import {
  answerEntry,
  answeredAsk,
  answeringV2,
  answersPage,
  answersV2Of,
  dismissedAskThread,
  replyEntry,
  SHIP_ANSWER,
  threadingV2,
  threadsV2Of,
  throughToken,
} from "./done-fixture";
import { installInboxApiMocks, mockCommentThreadReads, selectWords } from "./inbox-fixture";
import {
  address,
  inPhoneLayoutByDefault,
  mockIssueReads,
  onChangeAnswer,
  PHONE_LAYOUT_WIDTH,
  renderInbox,
  rowIds,
  setInboxViewport,
  shortRow,
  widenToReadingPane,
} from "./inbox-page-fixture";
import { DISMISSED_STRIDE_PX, layDismissedRows } from "./inbox-window-fixture";
import { answeredReferenceRoute, rowId } from "./list-row";
import { clearReplyDraft } from "./reply-drafts";

pressEachControlAtItsOwnPlace();

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();
inPhoneLayoutByDefault();

const restores: { mockRestore: () => void }[] = [];

beforeEach(() => {
  restores.push({ mockRestore: layDismissedRows("inbox-list", false) });
});

afterEach(() => {
  for (const mock of restores.splice(0)) mock.mockRestore();
});

function dismissedPage(rows: readonly MyReplyRow[]): MyRepliesResponse {
  return {
    as_of: "2026-10-12T00:00:00Z",
    limit: 200,
    offset: 0,
    rows: [...rows],
    total: rows.length,
  };
}

const NO_MARKS: MyAgreementsResponse = { limit: 200, offset: 0, rows: [], total: 0 };

function doneReads({
  answers,
  dismissed = [],
  issue,
  marks = NO_MARKS,
}: {
  answers: () => Promise<MyAnswersResponse> | MyAnswersResponse;
  dismissed?: readonly MyReplyRow[];
  issue?: (key: string) => Promise<IssueDetails>;
  marks?: MyAgreementsResponse | Error;
}) {
  restores.push(spyOn(api, "getInbox").mockResolvedValue([]));
  restores.push(spyOn(api, "listMyReplies").mockResolvedValue(dismissedPage(dismissed)));
  restores.push(
    spyOn(api, "listMyThreadsV2").mockResolvedValue(threadsV2Of(dismissedPage(dismissed)))
  );
  restores.push(
    marks instanceof Error
      ? spyOn(api, "listMyAgreements").mockRejectedValue(marks)
      : spyOn(api, "listMyAgreements").mockResolvedValue(marks)
  );
  restores.push(
    issue === undefined ? mockIssueReads() : spyOn(api, "getIssue").mockImplementation(issue)
  );
  const listMyAnswers = spyOn(api, "listMyAnswersV2").mockImplementation(
    answeringV2(async () => answers())
  );
  restores.push(listMyAnswers);
  return listMyAnswers;
}

function answeredQuestion(answer: AskAnswer, overrides: Partial<Ask> = {}): Ask {
  return {
    anchor: null,
    answer,
    artifact_id: null,
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    author: { id: "session-1", kind: "session" },
    block_id: null,
    created_at: "2026-10-08T00:00:00Z",
    edited_at: null,
    id: "ask-1",
    issue_key: "CORE-1",
    kind: "question",
    multiple: false,
    opened_event_id: 1,
    options: [{ label: "Ship" }, { label: "Hold" }],
    question: "Which release path?",
    state: "answered",
    urgency: "med",
    ...overrides,
  };
}

function askRead(ask: Ask, answers: AskAnswer[]): AskRead {
  return {
    answers,
    ask,
    claimant: null,
    edits: [],
    followers: [],
    replies: [],
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
  };
}

function muteRoute() {
  return answerRoute<(body: unknown) => Promise<MarkV2>>("PATCH", "/api/v2/me/marks/thread/*");
}

function cardShowsAnother(): AskRead {
  const other = { ...SHIP_ANSWER, at: "2026-10-08T01:00:00Z" };
  return askRead(answeredQuestion(other), [other]);
}

function row(id: string): HTMLElement {
  return shortRow(id);
}

function besideTheColumn(): () => void {
  restores.push(
    mockIssueReads(),
    spyOn(api, "listComments").mockResolvedValue([]),
    spyOn(api, "getAsk").mockImplementation(async (id) =>
      askRead(answeredQuestion(SHIP_ANSWER, { id }), [SHIP_ANSWER])
    )
  );
  return widenToReadingPane();
}

test("Done draws dismissed threads and answered asks with the Inbox's short row, newest handled first", async () => {
  const restoreViewport = besideTheColumn();
  doneReads({
    answers: () =>
      answersPage([
        replyEntry({ ask_id: "ask-reply", at: "2026-10-08T05:00:00Z", question: "Which colour?" }),
        answerEntry({ at: "2026-10-08T04:00:00Z" }),
        answerEntry({
          ask_id: "ask-token",
          at: "2026-10-08T02:00:00Z",
          event_id: 102,
          question: "Ship the token one?",
          through_token: throughToken(["person", "approve"]),
        }),
        answerEntry({
          ask_id: "ask-plain",
          at: "2026-10-08T01:00:00Z",
          event_id: 103,
          question: "Ship the plain one?",
          through_token: throughToken(["person"]),
        }),
      ]),
    dismissed: [
      replyRow("c1", { dismissed_at: "2026-10-08T03:00:00Z", subject: "A dismissed root" }),
    ],
  });
  restores.push(spyOn(api, "listAgents").mockResolvedValue([]));
  const { unmount } = renderInbox("/?show=done");
  try {
    await waitFor(() =>
      expect(rowIds()).toEqual(["ask-reply", "ask-1", "reply:c1", "ask-token", "ask-plain"])
    );
    for (const id of ["ask-reply", "ask-1", "ask-token", "ask-plain"]) {
      for (const marker of [
        "[data-inbox-row-head]",
        "[data-inbox-row-context]",
        "[data-inbox-row-actions]",
      ]) {
        expect(row(id).querySelector(marker), `${id} ${marker}`).not.toBeNull();
      }
    }
    await waitFor(() =>
      expect(row("ask-1").querySelector("[data-inbox-row-head]")?.textContent).toContain(
        "Which release path?"
      )
    );
    const ownerLink = within(row("ask-1")).getByRole("link", { name: /CORE-1/ });
    expect(ownerLink.closest("[data-inbox-row-context]")).not.toBeNull();
    expect(ownerLink).toHaveAttribute("href", "/issues/CORE-1");
    const handled = (id: string) => row(id).querySelector("[data-done-handled]");
    expect(handled("ask-reply")?.textContent).toBe("Replied");
    expect(handled("ask-1")?.textContent).toBe("Answered");
    expect(handled("ask-plain")?.textContent).toBe("Answered");
    expect(handled("ask-token")).toHaveAttribute("data-done-token", "");
    expect(handled("ask-token")?.textContent).toContain("answered through your token");
    expect(
      rowIds().filter((id) => row(id).textContent?.includes("through your token") === true)
    ).toEqual(["ask-token"]);
    const line = row("ask-1").querySelector<HTMLElement>("[data-done-act-line]") as HTMLElement;
    expect(within(line).getByRole("button", { name: "Agree" })).toHaveAttribute(
      "aria-pressed",
      "false"
    );
    expect(within(line).getByRole("button", { name: "Change answer" })).toBeTruthy();
    expect(row("ask-reply").querySelector("[data-done-act-line]")).toBeNull();
    expect(row("reply:c1").querySelector("[data-done-act-line]")).toBeNull();
    expect(
      row("reply:c1").querySelector('[data-inbox-dismiss="reply:c1"]')?.getAttribute("aria-label")
    ).toBe("Move to Inbox: A dismissed root");
    expect(document.querySelector('[data-inbox-show-more="done"]')).toBeNull();
  } finally {
    unmount();
    restoreViewport();
  }
});

test("Done offers Move to Inbox on a muted ask reassigned to the reader", async () => {
  const user = userEvent.setup();
  const restored = answerInboxDismisses().mockResolvedValue({ dismissed: 1 });
  doneReads({
    answers: () => answersPage([replyEntry({ ask_state: "open", waiting_on_person: "alice" })]),
    dismissed: [
      dismissedAskThread("ask-1", "2026-10-08T06:00:00Z", {
        muted: true,
        subject: "Which release path?",
      }),
    ],
  });
  const { unmount } = renderInbox("/?show=done");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["reply:ask-1"]));
    const thread = within(row("reply:ask-1"));
    expect(thread.getByText("Muted", { exact: true })).toBeInTheDocument();
    await user.click(thread.getByRole("button", { name: "Move to Inbox: Which release path?" }));
    await waitFor(() => expect(restored).toHaveBeenCalledTimes(1));
    expect(restored.mock.calls[0]?.[0]).toEqual({ restore: true, threads: ["reply:ask-1"] });
  } finally {
    unmount();
  }
});

test("e cannot restore the same Done row while its Mute's answer is out", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<MarkV2>();
  const mute = muteRoute().mockReturnValue(answer.promise);
  const restore = answerInboxDismisses().mockResolvedValue({ dismissed: 1 });
  const id = "reply:c1";
  doneReads({
    answers: () => answersPage([]),
    dismissed: [
      replyRow("c1", {
        dismissed_at: "2026-10-08T06:00:00Z",
        muted: false,
        subject: "Replay window",
      }),
    ],
  });
  const { queryClient, unmount } = renderInbox("/?show=done");
  try {
    await waitFor(() => expect(rowIds()).toEqual([id]));
    act(() => row(id).focus());
    await user.keyboard("m");
    await waitFor(() => expect(mute).toHaveBeenCalledTimes(1));
    act(() => row(id).focus());
    await user.keyboard("e");
    expect(
      writesOf(queryClient)
        .rows()
        .filter(({ subject }) => subject === "dismiss:dismissed")
    ).toHaveLength(1);
    expect(restore).not.toHaveBeenCalled();
    expect(rowIds()).toEqual([id]);

    await act(async () => answer.resolve(threadMark("c1", true)));
    await waitFor(() =>
      expect(
        within(row(id)).getByRole("button", { name: "Move to Inbox: Replay window" })
      ).not.toHaveAttribute("aria-disabled")
    );
    act(() => row(id).focus());
    await user.keyboard("e");
    await waitFor(() => expect(restore).toHaveBeenCalledTimes(1));
    expect(restore.mock.calls[0]?.[0]).toEqual({ restore: true, threads: [id] });
  } finally {
    await act(async () => answer.resolve(threadMark("c1", true)));
    unmount();
  }
});

test("Done rows from a server that sends no muted draw no Mute and keep their restore actions", async () => {
  const user = userEvent.setup();
  const mute = muteRoute().mockResolvedValue(threadMark("c1", true));
  doneReads({
    answers: () => answersPage([]),
    dismissed: [replyRow("c1", { dismissed_at: "2026-10-08T06:00:00Z", subject: "Replay window" })],
  });
  const restoreViewport = besideTheColumn();
  restores.push(spyOn(api, "getComment").mockReturnValue(new Promise(() => {})));
  const { unmount } = renderInbox("/?show=done");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["reply:c1"]));
    const ordinary = within(row("reply:c1"));
    await within(pane()).findByRole("button", { name: "Move to Inbox: Replay window" });
    expect(screen.queryByRole("button", { name: "Mute: Replay window" })).toBeNull();
    expect(screen.queryByText("Muted", { exact: true })).toBeNull();
    expect(ordinary.getByRole("button", { name: "Move to Inbox: Replay window" })).toBeEnabled();
    act(() => row("reply:c1").focus());
    await user.keyboard("m");
    expect(mute).not.toHaveBeenCalled();
  } finally {
    unmount();
    restoreViewport();
  }
});

function headOf(place: HTMLElement): HTMLElement {
  const head = place.querySelector<HTMLElement>("[data-ask-head-controls]");
  if (head === null) throw new Error("the card draws no head controls");
  return head;
}

function threadControls(head: HTMLElement): string[] {
  return [...head.querySelectorAll("button")]
    .filter((button) => button.closest("[data-ask-more-menu]") === null)
    .map((button) => button.getAttribute("aria-label") ?? "")
    .filter((name) => /^(Mute|Dismiss|Move to Inbox): /u.test(name));
}

test.each([
  ["the head", "button"],
  ["More", "menuitem"],
] as const)(
  "the open thread's card draws Mute before Dismiss in its head, and as a row of More where the head hides it, and Mute in %s mutes the thread",
  async (_place, role) => {
    const user = userEvent.setup();
    const mute = answerRoute<(body: unknown) => Promise<MarkV2>>(
      "PATCH",
      "/api/v2/me/marks/thread/c1"
    ).mockResolvedValue(threadMark("c1", true));
    const thread = replyRow("c1", { muted: false, subject: "Replay window" });
    doneReads({ answers: () => answersPage([]), dismissed: [thread] });
    const restoreViewport = besideTheColumn();
    restores.push(spyOn(api, "getComment").mockReturnValue(new Promise(() => {})));
    const { unmount } = renderInbox("/");
    try {
      await waitFor(() => expect(rowIds()).toEqual(["reply:c1"]));
      await within(pane()).findByRole("button", { name: "Dismiss: Replay window" });
      const head = headOf(pane());
      expect(threadControls(head)).toEqual(["Mute: Replay window", "Dismiss: Replay window"]);
      const inHead = within(head).getByRole("button", { name: "Mute: Replay window" });
      const place = inHead.closest<HTMLElement>("[data-head-mute]");
      if (place === null) throw new Error("Mute in the head has no place that gives way");
      const more = within(head).getByRole("button", { name: /^More/u });
      await user.click(more);
      const shown = await screen.findByRole("menu", { name: /^More/u });
      await within(shown).findByRole("menuitem", { name: "Open page" });
      expect(within(shown).queryByRole("menuitem", { name: /^Mute/u })).toBeNull();
      await user.click(more);
      if (role === "button") {
        await user.click(inHead);
      } else {
        restores.push(spyOn(place, "getClientRects").mockReturnValue([] as unknown as DOMRectList));
        await user.click(more);
        const menu = await screen.findByRole("menu", { name: /^More/u });
        const row = await within(menu).findByRole("menuitem", { name: "Mute: Replay window" });
        expect(row).not.toHaveAttribute("data-inbox-mute");
        await user.click(row);
      }
      await waitFor(() => expect(mute).toHaveBeenCalledTimes(1));
      expect(mute.mock.calls[0]?.[0]).toEqual({ muted: true, version: thread.version });
    } finally {
      unmount();
      restoreViewport();
    }
  }
);

test("a question's thread opened in the pane draws no Mute in its head and offers Mute as a row of its More", async () => {
  const user = userEvent.setup();
  const mute = answerRoute<(body: unknown) => Promise<MarkV2>>(
    "PATCH",
    "/api/v2/me/marks/thread/q1"
  ).mockResolvedValue(threadMark("q1", true));
  const thread = replyRow("q1", { kind: "ask", muted: false, subject: "Hand the lease back?" });
  doneReads({ answers: () => answersPage([]), dismissed: [thread] });
  const restoreViewport = besideTheColumn();
  restores.push(spyOn(api, "getAsk").mockReturnValue(new Promise(() => {})));
  const { unmount } = renderInbox("/");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["reply:q1"]));
    await within(pane()).findByRole("button", { name: "Dismiss: Hand the lease back?" });
    const head = headOf(pane());
    expect(threadControls(head)).toEqual(["Dismiss: Hand the lease back?"]);
    expect(head.querySelector("[data-head-mute], [data-inbox-mute]")).toBeNull();
    await user.click(within(head).getByRole("button", { name: /^More/u }));
    const menu = await screen.findByRole("menu", { name: /^More/u });
    await user.click(
      await within(menu).findByRole("menuitem", { name: "Mute: Hand the lease back?" })
    );
    await waitFor(() => expect(mute).toHaveBeenCalledTimes(1));
    expect(mute.mock.calls[0]?.[0]).toEqual({ muted: true, version: thread.version });
  } finally {
    unmount();
    restoreViewport();
  }
});

test("a thread from a server that sends no muted draws nothing of Mute in its head or its More", async () => {
  const user = userEvent.setup();
  doneReads({
    answers: () => answersPage([]),
    dismissed: [replyRow("c1", { subject: "Replay window" })],
  });
  const restoreViewport = besideTheColumn();
  restores.push(spyOn(api, "getComment").mockReturnValue(new Promise(() => {})));
  const { unmount } = renderInbox("/");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["reply:c1"]));
    await within(pane()).findByRole("button", { name: "Dismiss: Replay window" });
    const head = headOf(pane());
    expect(threadControls(head)).toEqual(["Dismiss: Replay window"]);
    expect(head.querySelector("[data-head-mute], [data-inbox-mute]")).toBeNull();
    const more = head.querySelector<HTMLElement>("[data-ask-more]");
    if (more === null) throw new Error("the head draws no More");
    await user.click(more);
    const menu = await screen.findByRole("menu", { name: /^More/u });
    expect((await within(menu).findAllByRole("menuitem")).length).toBeGreaterThan(0);
    expect(within(menu).queryByRole("menuitem", { name: /^Mute/u })).toBeNull();
  } finally {
    unmount();
    restoreViewport();
  }
});

test("an Agent conversation offers no Mute: its head, its More and m leave it alone", async () => {
  const user = userEvent.setup();
  const mute = muteRoute().mockResolvedValue(threadMark("a1", true));
  const thread = agentRow("a1");
  const id = rowId({ kind: "thread", thread });
  doneReads({ answers: () => answersPage([]), dismissed: [thread] });
  const restoreViewport = besideTheColumn();
  restores.push(
    spyOn(api, "listAgentComments").mockResolvedValue([]),
    spyOn(api, "listAgents").mockResolvedValue([])
  );
  const { unmount } = renderInbox("/");
  try {
    await waitFor(() => expect(rowIds()).toEqual([id]));
    await within(pane()).findByRole("button", { name: /^Dismiss: / });
    const head = headOf(pane());
    expect(threadControls(head)).toHaveLength(1);
    expect(head.querySelector("[data-head-mute], [data-inbox-mute]")).toBeNull();
    const more = head.querySelector<HTMLElement>("[data-ask-more]");
    if (more === null) throw new Error("the head draws no More");
    await user.click(more);
    const menu = await screen.findByRole("menu", { name: /^More/u });
    expect((await within(menu).findAllByRole("menuitem")).length).toBeGreaterThan(0);
    expect(within(menu).queryByRole("menuitem", { name: /^Mute/u })).toBeNull();
    await user.keyboard("{Escape}");
    act(() => row(id).focus());
    await user.keyboard("m");
    await afterFrameAndTasks();
    expect(mute).not.toHaveBeenCalled();
    expect(rowIds()).toEqual([id]);
  } finally {
    unmount();
    restoreViewport();
  }
});

test("in Done a muted thread's head says Muted in its status place and offers no Mute, and an ordinary dismissal's head offers Mute", async () => {
  const user = userEvent.setup();
  doneReads({
    answers: () => answersPage([]),
    dismissed: [
      replyRow("c2", { dismissed_at: "2026-10-08T06:00:00Z", muted: true, subject: "Stays muted" }),
      replyRow("c1", {
        dismissed_at: "2026-10-08T05:00:00Z",
        muted: false,
        subject: "Replay window",
      }),
    ],
  });
  const restoreViewport = besideTheColumn();
  restores.push(spyOn(api, "getComment").mockReturnValue(new Promise(() => {})));
  const { unmount } = renderInbox("/?show=done");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["reply:c2", "reply:c1"]));
    await within(pane()).findByRole("button", { name: "Move to Inbox: Stays muted" });
    const muted = headOf(pane());
    expect(threadControls(muted)).toEqual(["Move to Inbox: Stays muted"]);
    expect(muted.querySelector("[data-ask-head-status] [data-inbox-muted]")).toHaveTextContent(
      "Muted"
    );
    await user.click(row("reply:c1"));
    await within(pane()).findByRole("button", { name: "Move to Inbox: Replay window" });
    const ordinary = headOf(pane());
    expect(threadControls(ordinary)).toEqual([
      "Mute: Replay window",
      "Move to Inbox: Replay window",
    ]);
    expect(ordinary.querySelector("[data-inbox-muted]")).toBeNull();
  } finally {
    unmount();
    restoreViewport();
  }
});

test("Answered by keeps the answers an agent made through the reader's approve token, as its Filter row says", async () => {
  const user = userEvent.setup();
  const restoreViewport = besideTheColumn();
  doneReads({
    answers: () =>
      answersPage([
        answerEntry({ at: "2026-10-08T04:00:00Z" }),
        answerEntry({
          ask_id: "ask-token",
          at: "2026-10-08T02:00:00Z",
          event_id: 102,
          through_token: throughToken(["approve"]),
        }),
        answerEntry({
          ask_id: "ask-plain",
          at: "2026-10-08T01:00:00Z",
          event_id: 103,
          through_token: throughToken(["person"]),
        }),
      ]),
    dismissed: [replyRow("c1", { dismissed_at: "2026-10-08T03:00:00Z" })],
  });
  restores.push(spyOn(api, "listAgents").mockResolvedValue([]));
  const { unmount } = renderInbox("/?show=done&answered_by=agent");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-token"]));
    await user.click(screen.getByRole("button", { name: "Filter · 1" }));
    expect(
      within(screen.getByRole("dialog", { name: "Filter" })).getByRole("button", {
        name: "Filter by answered by",
      })
    ).toHaveTextContent("Answered byAn agent, through your token");
  } finally {
    unmount();
  }
  const you = renderInbox("/?show=done&answered_by=you");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-1", "ask-plain"]));
    await user.click(screen.getByRole("button", { name: "Filter · 1" }));
    expect(
      within(screen.getByRole("dialog", { name: "Filter" })).getByRole("button", {
        name: "Filter by answered by",
      })
    ).toHaveTextContent("Answered byYou");
  } finally {
    you.unmount();
    restoreViewport();
  }
});

test("changing Answered by releases an excluded Done row under the reader's hand", async () => {
  doneReads({
    answers: () =>
      answersPage([
        answerEntry({ at: "2026-10-08T04:00:00Z" }),
        answerEntry({
          ask_id: "ask-token",
          at: "2026-10-08T02:00:00Z",
          event_id: 102,
          through_token: throughToken(["approve"]),
        }),
      ]),
  });
  restores.push(spyOn(api, "listAgents").mockResolvedValue([]));
  const { unmount } = renderInbox(["/?show=done&answered_by=agent", "/?show=done"]);
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-1", "ask-token"]));
    // user-event's hover sends a fixed mouse sequence; the row's hold reads this pointerover alone.
    fireEvent.pointerOver(row("ask-1"));
    // Browser Back changes the query without moving the pointer resting over the excluded row.
    fireEvent.click(screen.getByRole("button", { name: "History back" }));
    await waitFor(() => expect(address()).toContain("answered_by=agent"));
    await waitFor(() => expect(rowIds()).toEqual(["ask-token"]));
  } finally {
    unmount();
  }
});

test("a presses Agree and r presses Change answer on the focused answered row", async () => {
  const user = userEvent.setup();
  doneReads({ answers: () => answersPage([answerEntry({ event_id: 101 })]) });
  restores.push(
    spyOn(api, "getAsk").mockResolvedValue(askRead(answeredQuestion(SHIP_ANSWER), [SHIP_ANSWER]))
  );
  const agreements = answerAgreements().mockImplementation(async (id, body) => ({
    agreed: body.agreed === true,
    agreed_at: "2026-10-08T07:00:00Z",
    answer_event_id: body.answer_event_id ?? 0,
    ask_id: id,
  }));
  const { unmount } = renderInbox("/?show=done");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-1"]));
    row("ask-1").focus();
    await user.keyboard("a");
    await waitFor(() => expect(agreements).toHaveBeenCalledTimes(1));
    expect(agreements.mock.calls[0]?.slice(0, 2)).toEqual([
      "ask-1",
      { agreed: true, answer_event_id: 101 },
    ]);
    row("ask-1").focus();
    await user.keyboard("r");
    const view = await screen.findByTestId("inbox-reading-view");
    expect(address()).toBe("/?item=ask-1&show=done");
    const card = await waitFor(() => {
      const found = view.querySelector<HTMLElement>('[data-answer-card="ask-1"]');
      if (found === null) throw new Error("no card");
      return found;
    });
    expect(await within(card).findByRole("button", { name: "Save answer" })).toBeTruthy();
  } finally {
    unmount();
  }
});

test("in Done, a after a press of the column's Agree takes the mark off, and r from there opens the change form", async () => {
  const widthWas = widenToReadingPane();
  const user = userEvent.setup();
  let agreed = false;
  doneReads({ answers: () => answersPage([answerEntry({ event_id: 101 })]) });
  restores.push(
    spyOn(api, "listMyAgreements").mockImplementation(async () =>
      agreed
        ? {
            limit: 200,
            offset: 0,
            rows: [
              {
                agreed_at: "2026-10-08T07:00:00Z",
                answer_at: SHIP_ANSWER.at,
                answer_event_id: 101,
                ask_id: "ask-1",
                current: true,
              },
            ],
            total: 1,
          }
        : NO_MARKS
    ),
    spyOn(api, "getAsk").mockResolvedValue(askRead(answeredQuestion(SHIP_ANSWER), [SHIP_ANSWER]))
  );
  const agreements = answerAgreements().mockImplementation(async (id, body) => {
    agreed = body.agreed === true;
    return {
      agreed,
      agreed_at: "2026-10-08T07:00:00Z",
      answer_event_id: body.answer_event_id ?? 0,
      ask_id: id,
    };
  });
  restores.push(agreements);
  const { unmount } = renderInbox("/?show=done");
  try {
    const pane = await screen.findByTestId("inbox-pane");
    const line = await waitFor(() => {
      const found = pane.querySelector<HTMLElement>("[data-ask-card] [data-done-act-line]");
      if (found === null) throw new Error("no act line in the card");
      return found;
    });
    await within(pane).findByRole("button", { name: "Change answer" });
    await user.click(within(line).getByRole("button", { name: "Agree" }));
    const mark = await within(line).findByRole("button", { name: /Agreed/ });
    await waitFor(() => expect(mark).not.toHaveAttribute("aria-disabled", "true"));
    expect(mark).toHaveFocus();
    await user.keyboard("a");
    await waitFor(() =>
      expect(agreements.mock.calls.map(([, body]) => body.agreed)).toEqual([true, false])
    );
    expect(mark).toHaveFocus();
    await user.keyboard("r");
    expect(await within(pane).findByRole("button", { name: "Save answer" })).toBeTruthy();
  } finally {
    unmount();
    widthWas();
  }
});

test("in Done, e on the issue link of an answered ask's thread moves the thread back to the Inbox", async () => {
  const widthWas = widenToReadingPane();
  const user = userEvent.setup();
  doneReads({
    answers: () => answersPage([answerEntry({ event_id: 101 })]),
    dismissed: [
      dismissedAskThread("ask-1", "2026-10-08T02:00:00Z", { subject: "Which release path?" }),
    ],
  });
  restores.push(
    spyOn(api, "getAsk").mockResolvedValue(askRead(answeredQuestion(SHIP_ANSWER), [SHIP_ANSWER]))
  );
  const moved = answerInboxDismisses().mockReturnValue(Promise.withResolvers<never>().promise);
  restores.push(moved);
  const { unmount } = renderInbox("/?show=done");
  try {
    const link = await waitFor(() => {
      const found = pane().querySelector<HTMLElement>(
        "[data-ask-card] [data-ask-card-head] a[data-issue-unit]"
      );
      if (found === null) throw new Error("no issue link in the card's head");
      return found;
    });
    act(() => link.focus());
    await user.keyboard("e");
    await waitFor(() => expect(moved).toHaveBeenCalledTimes(1));
    expect(moved.mock.calls[0]?.[0]).toMatchObject({ restore: true, threads: ["reply:ask-1"] });
  } finally {
    unmount();
    widthWas();
  }
});

function changeReads(): AnswerAskInput[] {
  const holdAnswer: AskAnswer = {
    at: "2026-10-08T09:00:00Z",
    selected: ["Hold"],
    text: null,
    user: "alice",
  };
  let changed = false;
  doneReads({
    answers: () =>
      answersPage([
        ...(changed ? [answerEntry({ answer: holdAnswer, at: holdAnswer.at, event_id: 105 })] : []),
        answerEntry({
          ask_id: "ask-newer",
          at: "2026-10-08T05:00:00Z",
          event_id: 104,
          question: "Freeze billing?",
          ref: "/issues/CORE-1/asks/ask-newer",
        }),
        answerEntry({ current: !changed, event_id: 101 }),
      ]),
  });
  restores.push(
    spyOn(api, "getAsk").mockImplementation(async (id) =>
      id === "ask-1"
        ? changed
          ? askRead(answeredQuestion(holdAnswer), [SHIP_ANSWER, holdAnswer])
          : askRead(answeredQuestion(SHIP_ANSWER), [SHIP_ANSWER])
        : askRead(answeredQuestion(SHIP_ANSWER, { id, question: "Freeze billing?" }), [SHIP_ANSWER])
    )
  );
  const sent: AnswerAskInput[] = [];
  const answerAsk = answerAskAnswers().mockImplementation(async (_id, input) => {
    sent.push(input);
    changed = true;
    return answeredQuestion(holdAnswer);
  });
  restores.push(answerAsk);
  return sent;
}

async function saveHold(user: UserEvent, form: HTMLElement) {
  await user.click(await within(form).findByRole("radio", { name: "Hold" }));
  await user.clear(within(form).getByLabelText("Your answer"));
  await user.click(within(form).getByRole("button", { name: "Save answer" }));
}

async function changeListed(): Promise<void> {
  await waitFor(() =>
    expect(row("ask-1").querySelector("[data-done-agree]")?.getAttribute("data-done-agree")).toBe(
      "105"
    )
  );
}

test("Change answer opens the seeded form in the column; after Save the row keeps its place, the card shows the change and no record repeats it", async () => {
  const widthWas = widenToReadingPane();
  const user = userEvent.setup();
  const sent = changeReads();
  const { unmount } = renderInbox("/?show=done");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-newer", "ask-1"]));
    await user.click(within(row("ask-1")).getByRole("button", { name: "Change answer" }));
    expect(address()).toBe("/?item=ask-1&show=done");
    const pane = await screen.findByTestId("inbox-pane");
    const ship = (await within(pane).findByRole("radio", { name: "Ship" })) as HTMLInputElement;
    expect(ship.checked).toBe(true);
    const card = pane.querySelector<HTMLElement>('[data-answer-card="ask-1"]') as HTMLElement;
    expect(card).not.toBeNull();
    expect(within(card).queryByText(/Answered by/)).not.toBeInTheDocument();
    await waitFor(() => expect(card.contains(document.activeElement)).toBe(true));
    await saveHold(user, card);
    await waitFor(() =>
      expect(sent).toEqual([
        { expected_answer_at: SHIP_ANSWER.at, expected_edited_at: null, selected: ["Hold"] },
      ])
    );
    await waitFor(() =>
      expect(row("ask-1").querySelector("[data-done-handled]")?.textContent).toBe("Answer changed")
    );
    expect(rowIds()).toEqual(["ask-newer", "ask-1"]);
    expect(within(row("ask-1")).getByRole("button", { name: "Agree" })).toHaveAttribute(
      "aria-pressed",
      "false"
    );
    await waitFor(() =>
      expect(
        pane.querySelector('[data-answer-card="ask-1"] [data-ask-result="answered"]')?.textContent
      ).toContain("Hold")
    );
    expect(within(pane).getByText("Show 1 earlier answer")).toBeTruthy();
    expect(pane.querySelector('[data-done-record="ask-1"]')).toBeNull();
  } finally {
    unmount();
    widthWas();
  }
});

test("the column's Change answer keeps the list's place after a save", async () => {
  const widthWas = widenToReadingPane();
  const user = userEvent.setup();
  const sent = changeReads();
  const { unmount } = renderInbox("/?show=done&item=ask-1");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-newer", "ask-1"]));
    const pane = await screen.findByTestId("inbox-pane");
    const card = await waitFor(() => {
      const found = pane.querySelector<HTMLElement>('[data-answer-card="ask-1"]');
      if (found === null) throw new Error("no card");
      return found;
    });
    await user.click(await within(card).findByRole("button", { name: "Change answer" }));
    await saveHold(user, card);
    await waitFor(() => expect(sent).toHaveLength(1));
    await changeListed();
    expect(rowIds()).toEqual(["ask-newer", "ask-1"]);
  } finally {
    unmount();
    widthWas();
  }
});

test("r on a drawer card opens that card's change form, and a save keeps the list's place", async () => {
  const user = userEvent.setup();
  const sent = changeReads();
  const { unmount } = renderInbox("/?show=done", { pane: false });
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-newer", "ask-1"]));
    await waitFor(() =>
      expect(
        within(row("ask-1").querySelector('[data-answer-card="ask-1"]') as HTMLElement).getByRole(
          "button",
          { name: "Change answer" }
        )
      ).toBeTruthy()
    );
    row("ask-1").focus();
    await user.keyboard("r");
    expect(await within(row("ask-1")).findByRole("button", { name: "Save answer" })).toBeTruthy();
    await saveHold(user, row("ask-1"));
    await waitFor(() => expect(sent).toHaveLength(1));
    await changeListed();
    expect(rowIds()).toEqual(["ask-newer", "ask-1"]);
  } finally {
    unmount();
  }
});

test("a cancelled Change answer opens no form when the reader comes back to its row", async () => {
  const widthWas = widenToReadingPane();
  const user = userEvent.setup();
  doneReads({
    answers: () =>
      answersPage([
        answerEntry({ event_id: 101 }),
        answerEntry({
          ask_id: "ask-2",
          at: "2026-10-08T02:00:00Z",
          event_id: 102,
          question: "Freeze billing?",
          ref: "/issues/CORE-1/asks/ask-2",
        }),
      ]),
  });
  restores.push(
    spyOn(api, "getAsk").mockImplementation(async (id) =>
      askRead(answeredQuestion(SHIP_ANSWER, { id }), [SHIP_ANSWER])
    )
  );
  const { unmount } = renderInbox("/?show=done");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-1", "ask-2"]));
    await user.click(within(row("ask-1")).getByRole("button", { name: "Change answer" }));
    const pane = () => screen.getByTestId("inbox-pane");
    await user.click(await within(pane()).findByRole("button", { name: "Cancel" }));
    expect(within(pane()).queryByRole("button", { name: "Save answer" })).toBeNull();
    await user.click(row("ask-2").querySelector("time") as HTMLElement);
    await waitFor(() => expect(address()).toBe("/?item=ask-2&show=done"));
    await waitFor(() => expect(pane().querySelector('[data-answer-card="ask-2"]')).not.toBeNull());
    await user.click(row("ask-1").querySelector("time") as HTMLElement);
    await waitFor(() => expect(address()).toBe("/?item=ask-1&show=done"));
    const card = await waitFor(() => {
      const found = pane().querySelector<HTMLElement>('[data-answer-card="ask-1"]');
      if (found === null) throw new Error("ask-1's card is not drawn");
      within(found).getByRole("button", { name: "Change answer" });
      return found;
    });
    expect(within(card).queryByRole("button", { name: "Save answer" })).toBeNull();
    expect(within(card).queryByRole("radio", { name: "Ship" })).toBeNull();
  } finally {
    unmount();
    widthWas();
  }
});

test("after leaving Done and coming back, the first Change answer opens its form", async () => {
  const widthWas = widenToReadingPane();
  const user = userEvent.setup();
  doneReads({ answers: () => answersPage([answerEntry({ event_id: 101 })]) });
  restores.push(
    spyOn(api, "getAsk").mockImplementation(async (id) =>
      askRead(answeredQuestion(SHIP_ANSWER, { id }), [SHIP_ANSWER])
    )
  );
  const { unmount } = renderInbox("/?show=done");
  try {
    const pane = () => screen.getByTestId("inbox-pane");
    await waitFor(() => expect(rowIds()).toEqual(["ask-1"]));
    await user.click(within(row("ask-1")).getByRole("button", { name: "Change answer" }));
    await user.click(await within(pane()).findByRole("button", { name: "Cancel" }));
    const done = () => document.querySelector<HTMLElement>("[data-done-control]") as HTMLElement;
    await user.click(done());
    await waitFor(() => expect(address()).toBe("/"));
    await user.click(done());
    await waitFor(() => expect(rowIds()).toEqual(["ask-1"]));
    await user.click(within(row("ask-1")).getByRole("button", { name: "Change answer" }));
    expect(await within(pane()).findByRole("button", { name: "Save answer" })).toBeDefined();
  } finally {
    unmount();
    widthWas();
  }
});

test("Change answer pressed again, by the row's button or by r, takes the reader into the open form and keeps its words", async () => {
  const widthWas = widenToReadingPane();
  const user = userEvent.setup();
  changeReads();
  const { unmount } = renderInbox("/?show=done");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-newer", "ask-1"]));
    const change = () => within(row("ask-1")).getByRole("button", { name: "Change answer" });
    await user.click(change());
    const pane = await screen.findByTestId("inbox-pane");
    const box = await within(pane).findByLabelText("Your answer");
    await user.clear(box);
    await user.type(box, "Second thoughts");

    await user.click(change());
    expect(within(pane).getByRole("radio", { name: "Ship" })).toHaveFocus();
    expect(within(pane).getByLabelText("Your answer")).toHaveValue("Second thoughts");

    act(() => row("ask-1").focus());
    await user.keyboard("r");
    expect(within(pane).getByRole("radio", { name: "Ship" })).toHaveFocus();
    expect(within(pane).getByLabelText("Your answer")).toHaveValue("Second thoughts");
  } finally {
    unmount();
    widthWas();
  }
});

test("the row's Change answer takes the reader into a form opened in the card and keeps its words", async () => {
  const widthWas = widenToReadingPane();
  const user = userEvent.setup();
  changeReads();
  const { unmount } = renderInbox("/?show=done&item=ask-1");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-newer", "ask-1"]));
    const pane = await screen.findByTestId("inbox-pane");
    await user.click(await within(pane).findByRole("button", { name: "Change answer" }));
    const box = await within(pane).findByLabelText("Your answer");
    await user.clear(box);
    await user.type(box, "Second thoughts");

    await user.click(within(row("ask-1")).getByRole("button", { name: "Change answer" }));
    expect(within(pane).getByLabelText("Your answer")).toHaveValue("Second thoughts");
    expect(within(pane).getByRole("radio", { name: "Ship" })).toHaveFocus();
  } finally {
    unmount();
    widthWas();
  }
});

test("Change answer pressed again after a failed read of the question reads it again", async () => {
  const widthWas = widenToReadingPane();
  const user = userEvent.setup();
  doneReads({ answers: () => answersPage([answerEntry({ event_id: 101 })]) });
  const getAsk = spyOn(api, "getAsk").mockRejectedValue(
    new ApiError(403, { code: "NOT_AUTHOR", error: "That question is not yours" })
  );
  restores.push(getAsk);
  const { unmount } = renderInbox("/?show=done");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-1"]));
    const change = () => within(row("ask-1")).getByRole("button", { name: "Change answer" });
    await user.click(change());
    const pane = await screen.findByTestId("inbox-pane");
    await within(pane).findByText(/That question is not yours/);
    const reads = getAsk.mock.calls.length;

    getAsk.mockResolvedValue(askRead(answeredQuestion(SHIP_ANSWER), [SHIP_ANSWER]));
    await user.click(change());
    await waitFor(() => expect(getAsk.mock.calls.length).toBeGreaterThan(reads));
    await within(pane).findByRole("button", { name: "Save answer" });
  } finally {
    unmount();
    widthWas();
  }
});

test("a Change answer whose ask is still being read leaves the focus where the reader moved it", async () => {
  const widthWas = widenToReadingPane();
  const user = userEvent.setup();
  doneReads({ answers: () => answersPage([answerEntry()]) });
  const held = Promise.withResolvers<AskRead>();
  restores.push(spyOn(api, "getAsk").mockImplementation(() => held.promise));
  const { unmount } = renderInbox("/?show=done");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-1"]));
    await user.click(within(row("ask-1")).getByRole("button", { name: "Change answer" }));
    const search = screen.getByRole("searchbox", { name: "Search asks" });
    act(() => search.focus());
    await act(async () => {
      held.resolve(askRead(answeredQuestion(SHIP_ANSWER), [SHIP_ANSWER]));
      await held.promise;
    });
    const pane = await screen.findByTestId("inbox-pane");
    expect(await within(pane).findByRole("button", { name: "Save answer" })).toBeTruthy();
    expect(search).toHaveFocus();
  } finally {
    unmount();
    widthWas();
  }
});

test("a Change answer leaves body focus alone after the reader's later control is removed", async () => {
  const widthWas = widenToReadingPane();
  const user = userEvent.setup();
  doneReads({ answers: () => answersPage([answerEntry()]) });
  const held = Promise.withResolvers<AskRead>();
  restores.push(spyOn(api, "getAsk").mockImplementation(() => held.promise));
  const later = document.createElement("button");
  later.textContent = "A later control";
  document.body.append(later);
  const { unmount } = renderInbox("/?show=done");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-1"]));
    await user.click(within(row("ask-1")).getByRole("button", { name: "Change answer" }));
    act(() => later.focus());
    expect(later).toHaveFocus();
    act(() => later.remove());
    expect(document.body).toHaveFocus();
    await act(async () => {
      held.resolve(askRead(answeredQuestion(SHIP_ANSWER), [SHIP_ANSWER]));
      await held.promise;
    });
    const pane = await screen.findByTestId("inbox-pane");
    expect(await within(pane).findByRole("button", { name: "Save answer" })).toBeTruthy();
    expect(document.body).toHaveFocus();
  } finally {
    later.remove();
    unmount();
    widthWas();
  }
});

test.each(
  ["subject", "chosen options", "answer", "reply"].flatMap((field) =>
    [1, 2].map((marks) => [field, marks] as const)
  )
)("Done reads its %s with %i leading byte order marks", async (field, marks) => {
  const widthWas = widenToReadingPane();
  const text = `${"\ufeff".repeat(marks)}CORE-1 confirmed\n\nCORE-2 ships Friday.`;
  const question = field === "subject" ? text : "Which release path?";
  const option = field === "chosen options" ? text : "Ship";
  const answer = field === "answer" ? text : "Go now.";
  const reply = field === "reply" ? text : "Ship it.";
  doneReads({
    answers: () =>
      answersPage([
        replyEntry({
          question,
          question_tree: displayTree(question),
          reply: { body: reply, body_tree: displayTree(reply), id: "comment-9" },
        }),
        answerEntry({
          answer: {
            ...SHIP_ANSWER,
            selected: [option],
            selected_trees: [displayTree(option) as DisplayTree],
            text: answer,
            text_tree: displayTree(answer),
          },
          question,
          question_tree: displayTree(question),
        }),
      ]),
  });
  restores.push(spyOn(api, "getAsk").mockResolvedValue(cardShowsAnother()));
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  for (const key of ["CORE-1", "CORE-2"]) {
    client.setQueryData(["issue-summary", key], {
      documents: [],
      key,
      project: "CORE",
      status: "in_progress",
      title: "Cut the release",
    });
  }
  restores.push(
    spyOn(api, "getIssueSummary").mockImplementation(() => Promise.withResolvers<never>().promise)
  );
  const { unmount } = renderInbox("/?show=done", { client });
  try {
    const pane = await screen.findByTestId("inbox-pane");
    const target = await waitFor(() => {
      const found =
        field === "subject"
          ? row("ask-1").querySelector<HTMLElement>("[data-inbox-row-head]")
          : pane.querySelector<HTMLElement>('[data-done-record="ask-1"]');
      if (found === null) throw new Error(`no ${field}`);
      expect(found.textContent).toContain("ships Friday.");
      return found;
    });
    await waitFor(() =>
      expect(
        [...target.querySelectorAll("[data-dispatch-ref]")].map((reference) =>
          reference.getAttribute("data-dispatch-ref")
        )
      ).toEqual(marks === 1 ? ["dispatch://CORE-1", "dispatch://CORE-2"] : ["dispatch://CORE-2"])
    );
  } finally {
    unmount();
    widthWas();
  }
});

test("the record draws each answer's chosen options from their trees, its text, and the Agree mark", async () => {
  const widthWas = widenToReadingPane();
  doneReads({
    answers: () =>
      answersPage([
        answerEntry({
          answer: {
            ...SHIP_ANSWER,
            selected: ["**Ship** it", "*hold* it"],
            selected_trees: [
              displayTree("**Sail** it") as DisplayTree,
              displayTree("*wait* it") as DisplayTree,
            ],
            text: "Go now.",
          },
          event_id: 101,
        }),
        answerEntry({
          answer: { ...SHIP_ANSWER, at: "2026-10-08T00:30:00Z", text: "Wait." },
          current: false,
          event_id: 100,
        }),
      ]),
    marks: {
      limit: 200,
      offset: 0,
      rows: [
        {
          agreed_at: "2026-10-08T04:00:00Z",
          answer_at: SHIP_ANSWER.at,
          answer_event_id: 101,
          ask_id: "ask-1",
          current: true,
        },
      ],
      total: 1,
    },
  });
  restores.push(spyOn(api, "getAsk").mockResolvedValue(cardShowsAnother()));
  const { unmount } = renderInbox("/?show=done");
  try {
    const pane = await screen.findByTestId("inbox-pane");
    const entry = await waitFor(() => {
      const found = [
        ...pane.querySelectorAll<HTMLElement>(
          'li[data-answer-row="ask-1"][data-done-entry="answer"]'
        ),
      ].find((each) => each.textContent?.includes("Go now."));
      if (found === undefined) throw new Error("no entry");
      return found;
    });
    await waitFor(() => expect(entry.querySelector("strong")?.textContent).toBe("Sail"));
    expect(entry.querySelector("em")?.textContent).toBe("wait");
    expect(within(entry).queryByText(/Ship|hold/)).toBeNull();
    await waitFor(() => expect(within(entry).getByText("Go now.")).toBeTruthy());
    expect(entry.querySelector("time")?.getAttribute("datetime")).toBe(SHIP_ANSWER.at);
    await waitFor(() => expect(entry.querySelector("[data-done-entry-agreed]")).not.toBeNull());
    const agreed = entry.querySelector("[data-done-entry-agreed]");
    expect(agreed?.textContent).toBe("Agreed");
    expect(agreed?.querySelector('svg[data-icon="check"]')).not.toBeNull();
    expect(within(row("ask-1")).getByRole("button", { name: /Agreed/ })).toHaveAttribute(
      "aria-pressed",
      "true"
    );
    await waitFor(() =>
      expect(
        within(pane.querySelector('[data-answer-card="ask-1"]') as HTMLElement).getByRole(
          "button",
          { name: "Change answer" }
        )
      ).toBeTruthy()
    );
    expect(within(pane).getAllByRole("button", { name: "Change answer" })).toHaveLength(1);
    expect(pane.querySelector("[data-done-act-line] [data-done-agree]")).not.toBeNull();
    expect(pane.querySelector("[data-inbox-owner]")).toHaveAttribute(
      "href",
      "/issues/CORE-1/asks/ask-1"
    );
    const head = pane.querySelector("[data-ask-card-head]") as HTMLElement;
    expect(within(head).getByRole("link", { name: /CORE-1/ })).toHaveAttribute(
      "href",
      "/issues/CORE-1"
    );
  } finally {
    unmount();
    widthWas();
  }
});

test("an answered item in Done draws the card's own head and no head above the card", async () => {
  const widthWas = widenToReadingPane();
  doneReads({ answers: () => answersPage([answerEntry({ event_id: 101 })]) });
  restores.push(
    spyOn(api, "getAsk").mockResolvedValue(askRead(answeredQuestion(SHIP_ANSWER), [SHIP_ANSWER]))
  );
  const { unmount } = renderInbox("/?show=done");
  try {
    const pane = await screen.findByTestId("inbox-pane");
    const card = await waitFor(() => {
      const found = pane.querySelector<HTMLElement>('[data-answer-card="ask-1"]');
      if (found === null) throw new Error("no answered card");
      return found;
    });
    await waitFor(() =>
      expect(within(card).getAllByRole("button", { name: "Change answer" })).toHaveLength(1)
    );
    expect(pane.querySelector("header")).toBeNull();
    expect(pane.querySelectorAll("[data-ask-card-head]")).toHaveLength(1);
    const head = card.querySelector<HTMLElement>("[data-ask-card-head]") as HTMLElement;
    expect(head).not.toBeNull();
    expect(card.querySelector("article[data-ask-card]")?.contains(head)).toBe(true);
    expect(pane.querySelector('[data-inbox-pane-body="answered"]')).not.toBeNull();
    expect(within(head).getByRole("link", { name: /CORE-1/ })).toHaveAttribute(
      "href",
      "/issues/CORE-1"
    );
    expect(head.querySelector("[data-inbox-owner]")).toHaveAttribute(
      "href",
      "/issues/CORE-1/asks/ask-1"
    );
    expect(head.getAttribute("data-ask-copy")).toBe(
      buildDispatchReference(
        answeredReferenceRoute(
          answeredAsk([answerEntry({ event_id: 101 })])
        ) as DispatchReferenceRoute
      )
    );
    expect(pane.querySelector("[data-done-record]")).toBeNull();
  } finally {
    unmount();
    widthWas();
  }
});

test("Done keeps the record when the card's read shows another answer than the record's", async () => {
  const widthWas = widenToReadingPane();
  doneReads({ answers: () => answersPage([answerEntry({ event_id: 101 })]) });
  restores.push(spyOn(api, "getAsk").mockResolvedValue(cardShowsAnother()));
  const { unmount } = renderInbox("/?show=done");
  try {
    const pane = await screen.findByTestId("inbox-pane");
    await waitFor(() =>
      expect(pane.querySelector('[data-answer-card="ask-1"] [data-ask-result]')).not.toBeNull()
    );
    expect(pane.querySelector('[data-done-record="ask-1"]')).not.toBeNull();
  } finally {
    unmount();
    widthWas();
  }
});

test("Done keeps the record when the card's read shows the ask open again", async () => {
  const widthWas = widenToReadingPane();
  doneReads({ answers: () => answersPage([answerEntry({ event_id: 101 })]) });
  restores.push(
    spyOn(api, "getAsk").mockResolvedValue(
      askRead(answeredQuestion(SHIP_ANSWER, { state: "open" }), [SHIP_ANSWER])
    )
  );
  const { unmount } = renderInbox("/?show=done");
  try {
    const pane = await screen.findByTestId("inbox-pane");
    await waitFor(() =>
      expect(pane.querySelector('[data-answer-card="ask-1"] [data-ask-card-head]')).not.toBeNull()
    );
    expect(pane.querySelector('[data-answer-card="ask-1"] [data-ask-result]')).toBeNull();
    expect(pane.querySelector('[data-done-record="ask-1"]')).not.toBeNull();
  } finally {
    unmount();
    widthWas();
  }
});

const HOLD_FIRST: AskAnswer = {
  at: "2026-10-08T02:00:00Z",
  selected: ["Hold"],
  text: null,
  user: "alice",
};
const heldFirst = answerEntry({
  answer: HOLD_FIRST,
  at: HOLD_FIRST.at,
  current: false,
  event_id: 100,
});
const changedTwice = askRead(answeredQuestion(SHIP_ANSWER), [HOLD_FIRST, SHIP_ANSWER]);
const heldFirstAgreed: MyAgreementsResponse = {
  limit: 200,
  offset: 0,
  rows: [
    {
      agreed_at: "2026-10-08T02:30:00Z",
      answer_at: HOLD_FIRST.at,
      answer_event_id: 100,
      ask_id: "ask-1",
      current: false,
    },
  ],
  total: 1,
};

test.each<[string, MyAnswerRow[], AskRead, MyAgreementsResponse, string[]]>([
  [
    "a changed answer leaves both answers to the card's result and its earlier answers",
    [answerEntry({ event_id: 101 }), heldFirst],
    changedTwice,
    NO_MARKS,
    [],
  ],
  [
    "a reply and then an answer keeps the reply alone",
    [answerEntry({ event_id: 101 }), replyEntry({ at: "2026-10-08T02:30:00Z" })],
    askRead(answeredQuestion(SHIP_ANSWER), [SHIP_ANSWER]),
    NO_MARKS,
    ["reply 2026-10-08T02:30:00Z"],
  ],
  [
    "an answer through a link that approves keeps its row",
    [answerEntry({ event_id: 101, through_token: throughToken(["person", "approve"]) })],
    askRead(answeredQuestion(SHIP_ANSWER), [SHIP_ANSWER]),
    NO_MARKS,
    [`answer ${SHIP_ANSWER.at}`],
  ],
  [
    "a question open again keeps both answers",
    [answerEntry({ event_id: 101 }), heldFirst],
    askRead(answeredQuestion(SHIP_ANSWER, { state: "open" }), [HOLD_FIRST, SHIP_ANSWER]),
    NO_MARKS,
    [`answer ${SHIP_ANSWER.at}`, `answer ${HOLD_FIRST.at}`],
  ],
  [
    "an earlier answer the reader agreed with keeps its row and its Agreed, and the current answer has none",
    [answerEntry({ event_id: 101 }), heldFirst],
    changedTwice,
    heldFirstAgreed,
    [`answer ${HOLD_FIRST.at} Agreed`],
  ],
])(
  "Done's record lists only what the card does not show: %s",
  async (_title, entries, read, marks, listed) => {
    const widthWas = widenToReadingPane();
    doneReads({ answers: () => answersPage(entries), marks });
    restores.push(spyOn(api, "getAsk").mockResolvedValue(read));
    const { unmount } = renderInbox("/?show=done");
    try {
      const pane = await screen.findByTestId("inbox-pane");
      const drawn = read.ask.state === "open" ? "[data-ask-card-head]" : "[data-ask-result]";
      await waitFor(() =>
        expect(pane.querySelector(`[data-answer-card="ask-1"] ${drawn}`)).not.toBeNull()
      );
      const record = () => pane.querySelector<HTMLElement>('[data-done-record="ask-1"]');
      const rows = () =>
        [...(record()?.querySelectorAll<HTMLElement>("li[data-answer-row]") ?? [])].map((entry) =>
          [
            entry.dataset.doneEntry,
            entry.querySelector("time")?.getAttribute("datetime"),
            ...(entry.querySelector("[data-done-entry-agreed]") === null ? [] : ["Agreed"]),
          ].join(" ")
        );
      await waitFor(() => expect(rows()).toEqual(listed));
      if (listed.length === 0) expect(record()).toBeNull();
      else expect(record()?.querySelector("h3")?.textContent).toEndWith(`· ${listed.length}`);
    } finally {
      unmount();
      widthWas();
    }
  }
);

async function expectSavedAnswerListed(record: () => HTMLElement | null) {
  await waitFor(() => expect(record()).not.toBeNull());
  const list = record() as HTMLElement;
  expect(within(list).getByText("Go now.")).toBeTruthy();
  expect(within(list).getByText("Ship")).toBeTruthy();
}

test("in the drawer, Change answer lists the saved answer and its note beside the form, also after the note changes, and Cancel leaves the list out again", async () => {
  const user = userEvent.setup();
  doneReads({ answers: () => answersPage([answerEntry({ event_id: 101 })]) });
  restores.push(
    spyOn(api, "getAsk").mockResolvedValue(askRead(answeredQuestion(SHIP_ANSWER), [SHIP_ANSWER]))
  );
  const { unmount } = renderInbox("/?show=done", { pane: false });
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-1"]));
    const result = () => row("ask-1").querySelector('[data-ask-result="answered"]');
    const record = () => row("ask-1").querySelector<HTMLElement>('[data-done-record="ask-1"]');
    await waitFor(() => expect(result()).not.toBeNull());
    expect(record()).toBeNull();
    await user.click(within(row("ask-1")).getByRole("button", { name: "Change answer" }));
    const box = await within(row("ask-1")).findByLabelText("Your answer");
    expect(result()).toBeNull();
    await expectSavedAnswerListed(record);
    await user.clear(box);
    await user.type(box, "Wait a day.");
    await expectSavedAnswerListed(record);
    await user.click(within(row("ask-1")).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(result()).not.toBeNull());
    expect(record()).toBeNull();
  } finally {
    unmount();
  }
});

test("Done draws no record that only repeats the result while the card's read is out, nor when the card draws it", async () => {
  const widthWas = widenToReadingPane();
  doneReads({
    answers: () => answersPage([answerEntry({ event_id: 101 })]),
    dismissed: [
      dismissedAskThread("ask-1", "2026-10-08T02:00:00Z", { subject: "Which release path?" }),
    ],
  });
  const held = Promise.withResolvers<AskRead>();
  restores.push(spyOn(api, "getAsk").mockReturnValue(held.promise));
  let seen = 0;
  const watch = new MutationObserver(() => {
    if (document.querySelector('[data-done-record="ask-1"]') !== null) seen += 1;
  });
  watch.observe(document.body, { childList: true, subtree: true });
  const { unmount } = renderInbox("/?show=done");
  try {
    const pane = await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(api.getAsk).toHaveBeenCalled());
    await waitFor(() => expect(pane.querySelector("[data-done-act-line]")).not.toBeNull());
    held.resolve(askRead(answeredQuestion(SHIP_ANSWER), [SHIP_ANSWER]));
    await waitFor(() => expect(pane.querySelector("[data-ask-result]")).not.toBeNull());
    expect(seen).toBe(0);
  } finally {
    watch.disconnect();
    unmount();
    widthWas();
  }
});

test("an ask that left the pane leaves no drawn result behind: back on it, Change answer lists its saved answer", async () => {
  const widthWas = widenToReadingPane();
  const user = userEvent.setup();
  doneReads({
    answers: () =>
      answersPage([
        answerEntry({ event_id: 101 }),
        answerEntry({
          ask_id: "ask-2",
          at: "2026-10-08T02:00:00Z",
          event_id: 102,
          question: "Freeze billing?",
          ref: "/issues/CORE-1/asks/ask-2",
        }),
      ]),
  });
  restores.push(
    spyOn(api, "getAsk").mockImplementation(async (id) =>
      askRead(answeredQuestion(SHIP_ANSWER, { id }), [SHIP_ANSWER])
    )
  );
  const { unmount } = renderInbox("/?show=done");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-1", "ask-2"]));
    const pane = () => screen.getByTestId("inbox-pane");
    const shown = async (id: string) => {
      await user.click(row(id).querySelector("time") as HTMLElement);
      await waitFor(() => expect(address()).toBe(`/?item=${id}&show=done`));
      await waitFor(() =>
        expect(pane().querySelector(`[data-answer-card="${id}"] [data-ask-result]`)).not.toBeNull()
      );
      expect(pane().querySelector("[data-done-record]")).toBeNull();
    };
    await shown("ask-1");
    await shown("ask-2");
    await shown("ask-1");
    await user.click(
      within(pane().querySelector('[data-answer-card="ask-1"]') as HTMLElement).getByRole(
        "button",
        { name: "Change answer" }
      )
    );
    await within(pane()).findByRole("button", { name: "Save answer" });
    await expectSavedAnswerListed(() =>
      pane().querySelector<HTMLElement>('[data-done-record="ask-1"]')
    );
  } finally {
    unmount();
    widthWas();
  }
});

const CORE_1_READ = {
  assignee: null,
  closed_at: null,
  key: "CORE-1",
  priority: 1,
  priority_from: null,
  resolved_priority: null,
  status: "in_progress",
  title: "Release train",
} as unknown as IssueDetails;

const DONE_SURFACES = [
  ["the reading column", true],
  ["the drawer", false],
] as const;

function answeredHead(): HTMLElement | null {
  return document.querySelector<HTMLElement>('[data-answer-card="ask-1"] [data-ask-card-head]');
}

test.each(DONE_SURFACES)(
  "an answered item in Done reads its issue and draws its priority and status in the head, in %s",
  async (_, pane) => {
    const widthWas = widenToReadingPane();
    const issueReads: string[] = [];
    doneReads({
      answers: () => answersPage([answerEntry({ event_id: 101 })]),
      issue: async (key) => {
        issueReads.push(key);
        return CORE_1_READ;
      },
    });
    restores.push(
      spyOn(api, "getAsk").mockResolvedValue(askRead(answeredQuestion(SHIP_ANSWER), [SHIP_ANSWER]))
    );
    const { unmount } = renderInbox("/?show=done", { pane });
    try {
      const head = await waitFor(() => {
        const found = answeredHead();
        if (found === null) throw new Error("no answered card head");
        return found;
      });
      expect(within(head).getByRole("link", { name: /CORE-1/ })).toHaveTextContent("Release train");
      expect(head.querySelector("[data-ask-head-priority]")).toHaveTextContent("P1");
      expect(head.querySelector('[data-status-glyph="in_progress"]')).not.toBeNull();
      expect(issueReads).toContain("CORE-1");
    } finally {
      unmount();
      widthWas();
    }
  }
);

test.each(DONE_SURFACES)(
  "an answered item in Done starts its ask and issue reads together and holds its skeleton until both land, in %s",
  async (_, pane) => {
    const widthWas = widenToReadingPane();
    const issue = Promise.withResolvers<IssueDetails>();
    const ask = Promise.withResolvers<AskRead>();
    const issueReads: string[] = [];
    doneReads({
      answers: () => answersPage([answerEntry({ event_id: 101 })]),
      issue: (key) => {
        issueReads.push(key);
        return issue.promise;
      },
    });
    restores.push(spyOn(api, "getAsk").mockReturnValue(ask.promise));
    const { unmount } = renderInbox("/?show=done", { pane });
    try {
      await waitFor(() => expect(api.getAsk).toHaveBeenCalled());
      await waitFor(() => expect(issueReads).toContain("CORE-1"));
      await act(async () => {
        ask.resolve(askRead(answeredQuestion(SHIP_ANSWER), [SHIP_ANSWER]));
        await afterFrameAndTasks();
      });
      expect(screen.getByRole("status", { name: "Loading the ask" })).toBeTruthy();
      expect(document.querySelector('[data-answer-card="ask-1"] [data-ask-body]')).toBeNull();
      await act(async () => {
        issue.resolve(CORE_1_READ);
        await afterFrameAndTasks();
      });
      const head = await waitFor(() => {
        const found = answeredHead();
        if (found === null) throw new Error("no answered card head");
        return found;
      });
      expect(head.querySelector("[data-ask-head-priority]")).toHaveTextContent("P1");
      expect(screen.queryByRole("status", { name: "Loading the ask" })).toBeNull();
    } finally {
      unmount();
      widthWas();
    }
  }
);

test.each(DONE_SURFACES)(
  "an answered item in Done whose issue read fails draws its card without priority and status, in %s",
  async (_, pane) => {
    const widthWas = widenToReadingPane();
    doneReads({
      answers: () => answersPage([answerEntry({ event_id: 101 })]),
      issue: async () => {
        throw new ApiError(503, { error: "The issue read was refused." });
      },
    });
    restores.push(
      spyOn(api, "getAsk").mockResolvedValue(askRead(answeredQuestion(SHIP_ANSWER), [SHIP_ANSWER]))
    );
    const { unmount } = renderInbox("/?show=done", { pane });
    try {
      const head = await waitFor(() => {
        const found = answeredHead();
        if (found === null) throw new Error("no answered card head");
        return found;
      });
      expect(within(head).getByRole("link", { name: /CORE-1/ })).toHaveTextContent("Release train");
      await afterFrameAndTasks();
      expect(head.querySelector("[data-ask-head-priority]")).toBeNull();
      expect(head.querySelector("[data-status-glyph]")).toBeNull();
    } finally {
      unmount();
      widthWas();
    }
  }
);

function before(first: Element, second: Element): boolean {
  return (first.compareDocumentPosition(second) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0;
}

for (const [surface, pane] of DONE_SURFACES) {
  for (const dismissed of [false, true]) {
    test(`an answered item in Done whose ask read fails keeps its head, with More's Open page and Copy reference${dismissed ? " and Move to Inbox" : ""}, the row's question, and its record, with the failure and Retry between them, in ${surface}${dismissed ? ", its thread dismissed" : ""}`, async () => {
      const user = userEvent.setup();
      const widthWas = widenToReadingPane();
      doneReads({
        answers: () => answersPage([answerEntry({ event_id: 101 })]),
        dismissed: dismissed
          ? [
              dismissedAskThread("ask-1", "2026-10-08T04:00:00Z", {
                subject: "Which release path?",
              }),
            ]
          : [],
        issue: async () => CORE_1_READ,
      });
      const getAsk = spyOn(api, "getAsk").mockRejectedValue(
        new ApiError(503, { error: "Dispatch could not read this ask just now." })
      );
      restores.push(getAsk);
      const { unmount } = renderInbox("/?show=done", { pane });
      try {
        const alert = await screen.findByRole("alert");
        expect(alert).toHaveTextContent(
          dismissed
            ? "Could not load this thread."
            : "Could not load the ask: Dispatch could not read this ask just now."
        );
        const record = await waitFor(() => {
          const found = document.querySelector('[data-done-record="ask-1"]');
          if (found === null) throw new Error("no record of the answers");
          return found;
        });
        const heads = document.querySelectorAll<HTMLElement>("[data-ask-card-head]");
        expect(heads).toHaveLength(1);
        const head = heads[0] as HTMLElement;
        expect(within(head).getByRole("link", { name: /CORE-1/ })).toHaveAttribute(
          "href",
          "/issues/CORE-1"
        );
        expect(before(head, alert)).toBe(true);
        expect(before(alert, record)).toBe(true);
        expect(
          screen
            .getAllByText("Which release path?")
            .filter((question) => before(head, question) && before(question, alert))
        ).not.toHaveLength(0);
        const kind = head.querySelector("[data-ask-kind]");
        if (dismissed) expect(kind).toHaveTextContent("Question");
        else expect(kind).toBeNull();
        const dismiss = head.querySelector('[data-inbox-dismiss="reply:ask-1"]');
        if (dismissed) expect(dismiss?.getAttribute("aria-label")).toMatch(/^Move to Inbox/);
        else expect(dismiss).toBeNull();
        await user.click(within(head).getByRole("button", { name: /^More/ }));
        const menu = screen.getByRole("menu", { name: /^More/ });
        expect(within(menu).getByRole("menuitem", { name: "Open page" })).toHaveAttribute(
          "href",
          "/issues/CORE-1/asks/ask-1"
        );
        expect(menu).toHaveTextContent("Copy reference");

        const reads = getAsk.mock.calls.length;
        getAsk.mockResolvedValue(askRead(answeredQuestion(SHIP_ANSWER), [SHIP_ANSWER]));
        await user.click(within(alert).getByRole("button", { name: "Retry" }));
        await waitFor(() => expect(getAsk.mock.calls.length).toBeGreaterThan(reads));
        await waitFor(() =>
          expect(document.querySelector('[data-ask-card="ask-1"] [data-ask-record]')).not.toBeNull()
        );
        expect(screen.queryByRole("alert")).toBeNull();
      } finally {
        unmount();
        widthWas();
      }
    });
  }
}

test("a mark made through a personal token draws no Agreed and leaves Agree unpressed", async () => {
  const widthWas = widenToReadingPane();
  const earlier = "2026-10-08T02:00:00Z";
  doneReads({
    answers: () =>
      answersPage([
        answerEntry({ event_id: 101 }),
        answerEntry({
          answer: { ...SHIP_ANSWER, at: earlier, selected: ["Hold"] },
          at: earlier,
          current: false,
          event_id: 100,
        }),
      ]),
    marks: {
      limit: 200,
      offset: 0,
      rows: [
        {
          agreed_at: "2026-10-08T04:00:00Z",
          answer_at: SHIP_ANSWER.at,
          answer_event_id: 101,
          ask_id: "ask-1",
          current: true,
          through_token: { session: "session-agent", token_name: "ship-bot" },
        },
        {
          agreed_at: "2026-10-08T02:30:00Z",
          answer_at: earlier,
          answer_event_id: 100,
          ask_id: "ask-1",
          current: false,
        },
      ],
      total: 2,
    },
  });
  restores.push(spyOn(api, "getAsk").mockResolvedValue(cardShowsAnother()));
  const { unmount } = renderInbox("/?show=done");
  try {
    const pane = await screen.findByTestId("inbox-pane");
    const entryAt = (at: string) =>
      [
        ...pane.querySelectorAll<HTMLElement>(
          'li[data-answer-row="ask-1"][data-done-entry="answer"]'
        ),
      ].find((entry) => entry.querySelector("time")?.getAttribute("datetime") === at);
    await waitFor(() =>
      expect(entryAt(earlier)?.querySelector("[data-done-entry-agreed]")).not.toBeNull()
    );
    expect(entryAt(SHIP_ANSWER.at)).toBeDefined();
    expect(entryAt(SHIP_ANSWER.at)?.querySelector("[data-done-entry-agreed]")).toBeNull();
    const agree = row("ask-1").querySelector<HTMLElement>("[data-done-agree]") as HTMLElement;
    expect(agree).toHaveAttribute("aria-pressed", "false");
    expect(agree.textContent).toBe("Agree");
  } finally {
    unmount();
    widthWas();
  }
});

test.each<[string, Partial<NonNullable<MyAnswerRow["reply"]>>, (text: string) => void]>([
  [
    "a link in a reply is a link the reader can follow",
    { body: "See [the palette](https://example.com/palette)." },
    () => undefined,
  ],
  [
    "a reply whose comment was deleted reads as deleted and gives no part of its body",
    {
      body: "Does blue count?",
      deleted_at: "2026-10-08T02:30:00Z",
      deleted_by: { id: "alice", kind: "user" },
    },
    (text) => {
      expect(text).toContain("Deleted by alice");
      expect(text).not.toContain("Does blue count?");
    },
  ],
  [
    "a reply whose comment was edited says so on its label",
    { body: "Blue.", edited_at: "2026-10-08T02:30:00Z" },
    (text) => expect(text).toContain("Replied · edited: Blue."),
  ],
  [
    "a reply nobody edited carries no edited mark",
    { body: "Blue." },
    (text) => {
      expect(text).toContain("Replied: Blue.");
      expect(text).not.toContain("edited");
    },
  ],
])("the record: %s", async (title, reply, check) => {
  const widthWas = widenToReadingPane();
  doneReads({
    answers: () =>
      answersPage([
        replyEntry({
          ask_id: "ask-2",
          ask_state: "open",
          owner: { document: { name: "Design notes", project: "CORE", slug: "design-notes" } },
          question: "Which colour?",
          ref: "/projects/CORE/documents/design-notes?ask=ask-2",
          reply: { id: "comment-1", ...reply } as NonNullable<MyAnswerRow["reply"]>,
        }),
      ]),
  });
  restores.push(
    spyOn(api, "getAsk").mockResolvedValue(
      askRead(answeredQuestion(SHIP_ANSWER, { id: "ask-2", issue_key: null, state: "open" }), [])
    )
  );
  const { unmount } = renderInbox("/?show=done");
  try {
    const pane = await screen.findByTestId("inbox-pane");
    const entry = await waitFor(() => {
      const found = pane.querySelector<HTMLElement>(
        'li[data-answer-row="ask-2"][data-done-entry="reply"]'
      );
      if (found === null) throw new Error("no reply entry");
      return found;
    });
    if (title.startsWith("a link")) {
      const link = await waitFor(() => within(entry).getByRole("link", { name: "the palette" }));
      expect(link).toHaveAttribute("href", "https://example.com/palette");
    } else {
      await waitFor(() => check(entry.textContent ?? ""));
    }
    expect(row("ask-2").querySelector("[data-done-act-line]")).toBeNull();
    expect(pane.querySelector("[data-inbox-owner]")).toHaveAttribute(
      "href",
      "/projects/CORE/documents/design-notes?ask=ask-2"
    );
    const head = pane.querySelector("[data-ask-card-head]") as HTMLElement;
    expect(within(head).getByRole("link", { name: /Design notes/ })).toHaveAttribute(
      "href",
      "/projects/CORE/documents/design-notes"
    );
  } finally {
    unmount();
    widthWas();
  }
});

test("Show more reads the next page of answers and draws it", async () => {
  const user = userEvent.setup();
  const widthWas = widenToReadingPane();
  restores.push(
    spyOn(api, "getAsk").mockImplementation(async (id) =>
      askRead(answeredQuestion(SHIP_ANSWER, { id }), [SHIP_ANSWER])
    )
  );
  const firstPage = Array.from({ length: 50 }, (_, index) =>
    answerEntry({
      ask_id: `ask-${index}`,
      at: `2026-10-08T03:${String(59 - index).padStart(2, "0")}:00Z`,
      event_id: 1000 + index,
    })
  );
  const listMyAnswers = doneReads({
    answers: () => answersPage(firstPage, 51, 0),
  });
  listMyAnswers.mockImplementation(
    answeringV2(async ({ offset }) =>
      offset === 0
        ? answersPage(firstPage, 51, 0)
        : answersPage(
            [answerEntry({ ask_id: "ask-last", at: "2026-10-07T00:00:00Z", event_id: 2000 })],
            51,
            50
          )
    )
  );
  const { unmount } = renderInbox("/?show=done");
  try {
    const more = await waitFor(() => {
      const found = document.querySelector<HTMLElement>('[data-inbox-show-more="done"]');
      if (found === null) throw new Error("no Show more");
      return found;
    });
    expect(more.textContent).toBe("Show more");
    expect(shortRow("ask-0")).toHaveAttribute("aria-setsize", "50");
    expect(rowIds().length).toBeLessThan(50);
    await user.click(more);
    await waitFor(() => expect(shortRow("ask-0")).toHaveAttribute("aria-setsize", "51"));
    const list = screen.getByTestId("inbox-list");
    act(() => {
      list.scrollTop = 50 * DISMISSED_STRIDE_PX;
      list.dispatchEvent(new Event("scroll"));
    });
    await waitFor(() => expect(rowIds()).toContain("ask-last"));
    expect(listMyAnswers).toHaveBeenLastCalledWith(
      { limit: 50, offset: 50 },
      expect.any(AbortSignal)
    );
    expect(shortRow("ask-last")).toHaveAttribute("aria-setsize", "51");
    expect(rowIds().length).toBeLessThan(51);
    expect(document.querySelector('[data-inbox-show-more="done"]')).toBeNull();
  } finally {
    unmount();
    widthWas();
  }
});

test("Show more pressed without a connection hands the focus on once the last page is in", async () => {
  const widthWas = widenToReadingPane();
  restores.push(
    spyOn(api, "getAsk").mockImplementation(async (id) =>
      askRead(answeredQuestion(SHIP_ANSWER, { id }), [SHIP_ANSWER])
    )
  );
  const firstPage = Array.from({ length: 50 }, (_, index) =>
    answerEntry({
      ask_id: `ask-${index}`,
      at: `2026-10-08T03:${String(59 - index).padStart(2, "0")}:00Z`,
      event_id: 1000 + index,
    })
  );
  const listMyAnswers = doneReads({ answers: () => answersPage(firstPage, 51, 0) });
  listMyAnswers.mockImplementation(
    answeringV2(async ({ offset }) =>
      offset === 0
        ? answersPage(firstPage, 51, 0)
        : answersPage(
            [answerEntry({ ask_id: "ask-last", at: "2026-10-07T00:00:00Z", event_id: 2000 })],
            51,
            50
          )
    )
  );
  const { unmount } = renderInbox("/?show=done", { main: true });
  try {
    const more = await waitFor(() => {
      const found = document.querySelector<HTMLElement>('[data-inbox-show-more="done"]');
      if (found === null) throw new Error("no Show more");
      return found;
    });
    await pressWithoutConnection(userEvent.setup(), more, "Show more");
    await waitFor(() => expect(more).not.toBeInTheDocument());
    await afterFrameAndTasks();
    const list = screen.getByTestId("inbox-list");
    act(() => {
      list.scrollTop = 50 * DISMISSED_STRIDE_PX;
      list.dispatchEvent(new Event("scroll"));
    });
    await waitFor(() => expect(shortRow("ask-last")).toHaveFocus());
  } finally {
    unmount();
    widthWas();
  }
});

async function lastAnswerHeld() {
  restores.push(
    spyOn(api, "getAsk").mockImplementation(async (id) =>
      askRead(answeredQuestion(SHIP_ANSWER, { id }), [SHIP_ANSWER])
    )
  );
  const firstPage = Array.from({ length: 50 }, (_, index) =>
    answerEntry({
      ask_id: `ask-${index}`,
      at: `2026-10-08T03:${String(59 - index).padStart(2, "0")}:00Z`,
      event_id: 1000 + index,
    })
  );
  const lastPage = Promise.withResolvers<MyAnswersResponse>();
  const listMyAnswers = doneReads({ answers: () => answersPage(firstPage, 51, 0) });
  listMyAnswers.mockImplementation(
    answeringV2(async ({ offset }) =>
      offset === 0 ? answersPage(firstPage, 51, 0) : lastPage.promise
    )
  );
  const { unmount } = renderInbox("/?show=done", { main: true });
  const more = await waitFor(() => {
    const found = document.querySelector<HTMLElement>('[data-inbox-show-more="done"]');
    if (found === null) throw new Error("no Show more");
    return found;
  });
  const list = screen.getByTestId("inbox-list");
  const scrollTo = (top: number) =>
    act(() => {
      list.scrollTop = top;
      list.dispatchEvent(new Event("scroll"));
    });
  act(() => more.focus({ preventScroll: true }));
  await userEvent.setup().keyboard("{Enter}");
  await waitFor(() => expect(more).toHaveTextContent("Loading…"));
  return {
    answer: async () => {
      const scrolls: string[] = [];
      const stop = watchScrolls(({ element, how }) =>
        scrolls.push(
          `${how} of ${element?.getAttribute("data-testid") ?? element?.tagName ?? "the window"}`
        )
      );
      try {
        await act(async () =>
          lastPage.resolve(
            answersPage(
              [answerEntry({ ask_id: "ask-last", at: "2026-10-07T00:00:00Z", event_id: 2000 })],
              51,
              50
            )
          )
        );
        await waitFor(() => expect(more).not.toBeInTheDocument());
        await afterFrameAndTasks();
      } finally {
        stop();
      }
      return scrolls;
    },
    list,
    more,
    scrollByWheel: (by: number) => {
      act(() => {
        list.dispatchEvent(new Event("wheel", { bubbles: true }));
      });
      scrollTo(list.scrollTop + by);
    },
    unmount,
  };
}

test("Show more's last page leaves the list where the reader scrolled it while the page loaded, and gives the first new row the focus where the list draws it", async () => {
  const widthWas = widenToReadingPane();
  const held = await lastAnswerHeld();
  try {
    held.scrollByWheel(37 * DISMISSED_STRIDE_PX);
    const taken = held.list.scrollTop;
    expect(held.more).toHaveFocus();
    expect(await held.answer()).toEqual([]);
    expect(held.list.scrollTop).toBe(taken);
    expect(rowIds()).toContain("ask-last");
    expect(shortRow("ask-last")).toHaveFocus();
  } finally {
    held.unmount();
    widthWas();
  }
});

test("Show more's last page leaves the list where the reader scrolled it while the page loaded, and gives the focus to the drawn row nearest the first new one where the list does not draw it", async () => {
  const widthWas = widenToReadingPane();
  const held = await lastAnswerHeld();
  try {
    held.scrollByWheel(530);
    expect(held.more).toHaveFocus();
    expect(await held.answer()).toEqual([]);
    expect(held.list.scrollTop).toBe(530);
    expect(rowIds()).not.toContain("ask-last");
    const drawn = [...held.list.querySelectorAll<HTMLElement>("[data-inbox-row]")];
    expect(document.activeElement?.closest("[data-inbox-row]")).toBe(drawn.at(-1) ?? null);
  } finally {
    held.unmount();
    widthWas();
  }
});

test("Done with nothing in it says what comes here", async () => {
  doneReads({ answers: () => answersPage([]) });
  const { unmount } = renderInbox("/?show=done");
  try {
    expect(
      await screen.findByText(
        "Nothing here yet. The threads you dismiss and the asks you answer come here."
      )
    ).toBeTruthy();
  } finally {
    unmount();
  }
});

test("a refused read of the Agree marks holds each Agree and says the read failed", async () => {
  const user = userEvent.setup();
  doneReads({
    answers: () => answersPage([answerEntry({ event_id: 101 })]),
    marks: new Error("Dispatch is down"),
  });
  const agreements = answerAgreements();
  const { unmount } = renderInbox("/?show=done");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-1"]));
    const failed = await waitFor(() => {
      const found = document.querySelector<HTMLElement>("[data-done-marks-failed]");
      if (found === null) throw new Error("no line for the refused marks read");
      return found;
    });
    expect(within(failed).getByRole("alert").querySelector("p")?.textContent).toBe(
      "Could not load your Agree marks: Dispatch is down"
    );
    const agree = within(row("ask-1")).getByRole("button", { name: "Agree" });
    expect(agree).toHaveAttribute("aria-disabled", "true");
    await user.click(agree);
    expect(agreements).not.toHaveBeenCalled();
  } finally {
    unmount();
  }
});

test("a refused read of the Agree marks offers Retry, which reads the marks again", async () => {
  const user = userEvent.setup();
  let refuse = true;
  restores.push(spyOn(api, "getInbox").mockResolvedValue([]));
  restores.push(spyOn(api, "listMyThreadsV2").mockResolvedValue(threadsV2Of(dismissedPage([]))));
  restores.push(mockIssueReads());
  restores.push(
    spyOn(api, "listMyAnswersV2").mockResolvedValue(
      answersV2Of(answersPage([answerEntry({ event_id: 101 })]))
    )
  );
  const marks = spyOn(api, "listMyAgreements").mockImplementation(async () => {
    if (refuse) throw new Error("Dispatch is down");
    return NO_MARKS;
  });
  restores.push(marks);
  const { unmount } = renderInbox("/?show=done");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-1"]));
    const line = await waitFor(() => {
      const found = document.querySelector<HTMLElement>("[data-done-marks-failed]");
      if (found === null) throw new Error("no line for the refused marks read");
      return found;
    });
    const reads = marks.mock.calls.length;
    refuse = false;
    await user.click(within(line).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(document.querySelector("[data-done-marks-failed]")).toBeNull());
    expect(marks.mock.calls.length).toBeGreaterThan(reads);
  } finally {
    unmount();
  }
});

test("the answers and their Agree marks that Dispatch refuses to read stand in lines without Retry", async () => {
  const refused = new ApiError(403, { error: "You may not read this" });
  doneReads({ answers: () => answersPage([answerEntry({ event_id: 101 })]), marks: refused });
  const { queryClient, unmount } = renderInbox("/?show=done");
  const lines = () => [
    ...document.querySelectorAll<HTMLElement>(
      "[data-done-answers-failed], [data-done-marks-failed]"
    ),
  ];
  try {
    await waitFor(() => expect(lines()).toHaveLength(1));
    spyOn(api, "listMyAnswersV2").mockRejectedValue(refused);
    await act(() => queryClient.invalidateQueries({ queryKey: myAnswersQuery().queryKey }));
    await waitFor(() => expect(lines()).toHaveLength(2));
    for (const line of lines()) {
      expect(line).toHaveTextContent("You may not read this");
      expect(within(line).queryByRole("button", { name: "Retry" })).toBeNull();
    }
  } finally {
    unmount();
  }
});

function donePages(list: "answers" | "dismissed threads") {
  const state: { first: "down" | "loads" | Promise<void> } = { first: "loads" };
  const firstRead = async () => {
    if (state.first === "down") throw new ApiError(503, { error: "Dispatch is down" });
    if (state.first !== "loads") await state.first;
  };
  const minute = (index: number) => String(59 - index).padStart(2, "0");
  const answers = Array.from({ length: 50 }, (_, index) =>
    answerEntry({
      ask_id: `ask-${index}`,
      at: `2026-10-08T03:${minute(index)}:00Z`,
      event_id: 1000 + index,
    })
  );
  const lastAnswer = answerEntry({
    ask_id: "ask-last",
    at: "2026-10-07T00:00:00Z",
    event_id: 2000,
  });
  const otherAnswer = answerEntry({ ask_id: "ask-other", at: "2026-10-09T00:00:00Z" });
  const threads = Array.from({ length: 50 }, (_, index) =>
    replyRow(`c${index}`, { dismissed_at: `2026-10-08T03:${minute(index)}:00Z` })
  );
  restores.push(mockCommentThreadReads([]));
  const lastThread = replyRow("c-last", { dismissed_at: "2026-10-07T00:00:00Z" });
  doneReads({ answers: () => answersPage([]) }).mockImplementation(
    answeringV2(async ({ offset }) => {
      if (list !== "answers") return answersPage([otherAnswer]);
      if (offset === 50) return answersPage([lastAnswer], 51, 50);
      await firstRead();
      return answersPage(answers, 51, 0);
    })
  );
  spyOn(api, "listMyThreadsV2").mockImplementation(
    threadingV2(async (input) => {
      if (list === "answers") {
        return dismissedPage([replyRow("other", { dismissed_at: "2026-10-09T00:00:00Z" })]);
      }
      if (input?.before !== undefined) return dismissedPage([lastThread]);
      await firstRead();
      return { ...dismissedPage(threads), limit: threads.length };
    })
  );
  restores.push(
    spyOn(api, "getAsk").mockImplementation(async (id) =>
      askRead(answeredQuestion(SHIP_ANSWER, { id }), [SHIP_ANSWER])
    )
  );
  return {
    line: () =>
      document.querySelector<HTMLElement>(
        list === "answers" ? "[data-done-answers-failed]" : "[data-done-dismissed-failed]"
      ),
    listed: () =>
      document.querySelector("[data-inbox-row][aria-setsize]")?.getAttribute("aria-setsize"),
    otherRow: list === "answers" ? "reply:other" : "ask-other",
    queryKey: (list === "answers" ? myAnswersQuery() : dismissedThreadsQuery()).queryKey,
    state,
  };
}

test.each(["answers", "dismissed threads"] as const)(
  "a failed refresh of the %s in Done keeps its line and Retry when Show more brings the next page, until the list is read again",
  async (list) => {
    const user = userEvent.setup();
    const widthWas = widenToReadingPane();
    const pages = donePages(list);
    const { queryClient, unmount } = renderInbox("/?show=done");
    try {
      await waitFor(() => expect(pages.listed()).toBe("51"));
      expect(pages.line()).toBeNull();
      pages.state.first = "down";
      await act(() => queryClient.invalidateQueries({ queryKey: pages.queryKey }));
      await waitFor(() => expect(pages.line()).toHaveTextContent("Dispatch is down"));

      await user.click(screen.getByRole("button", { name: "Show more" }));
      await waitFor(() => expect(pages.listed()).toBe("52"));
      await afterFrameAndTasks();
      expect(pages.line()).toHaveTextContent("Dispatch is down");

      pages.state.first = "loads";
      await user.click(within(pages.line() as HTMLElement).getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(pages.line()).toBeNull());
      expect(pages.listed()).toBe("52");
    } finally {
      unmount();
      widthWas();
    }
  }
);

test.each(["answers", "dismissed threads"] as const)(
  "Retry of the %s that Done could not load keeps the line and the other rows, and is held until the read answers",
  async (list) => {
    const user = userEvent.setup();
    const widthWas = widenToReadingPane();
    const pages = donePages(list);
    pages.state.first = "down";
    const { unmount } = renderInbox("/?show=done");
    try {
      await waitFor(() => expect(pages.line()).toHaveTextContent("Dispatch is down"));
      await waitFor(() => expect(rowIds()).toEqual([pages.otherRow]));
      const out = Promise.withResolvers<void>();
      pages.state.first = out.promise;
      const retry = within(pages.line() as HTMLElement).getByRole("button", { name: "Retry" });
      await user.click(retry);
      await afterFrameAndTasks();
      expect(pages.line()).toHaveTextContent("Dispatch is down");
      expect(rowIds()).toEqual([pages.otherRow]);
      expect(retry).toBeInTheDocument();
      expect(retry).toHaveAttribute("aria-disabled", "true");

      await act(async () => out.resolve());
      await waitFor(() => expect(pages.line()).toBeNull());
      expect(pages.listed()).toBe("51");
    } finally {
      unmount();
      widthWas();
    }
  }
);

async function retryWithoutConnection(
  line: () => HTMLElement | null,
  queryClient: QueryClient,
  queryKey: QueryKey
): Promise<void> {
  const cache = queryClient.getQueryCache();
  const failed = new Set(cache.findAll({ queryKey }));
  let asked = 0;
  const stop = cache.subscribe((event) => {
    if (event.type === "updated" && event.action.type === "fetch" && failed.has(event.query)) {
      asked += 1;
    }
  });
  const retry = within(line() as HTMLElement).getByRole("button", { name: "Retry" });
  act(() => {
    onlineManager.setOnline(false);
    retry.focus();
  });
  await userEvent.keyboard("{Enter}");
  await afterFrameAndTasks();
  expect(retry).toBeInTheDocument();
  expect(retry).toHaveAttribute("aria-disabled", "true");
  expect(document.activeElement).toBe(retry);
  await userEvent.keyboard("{Enter}");
  await afterFrameAndTasks();
  expect(asked).toBe(1);

  act(() => onlineManager.setOnline(true));
  await waitFor(() => expect(line()).toBeNull());
  await afterFrameAndTasks();
  expect(asked).toBe(1);
  stop();
  expect(screen.getByRole("main")).toContainElement(document.activeElement as HTMLElement);
}

test.each(
  (["answers", "dismissed threads"] as const).flatMap((list) => [
    { failed: "first read", list },
    { failed: "refresh", list },
  ])
)(
  "Retry of a failed $failed of the $list in Done, pressed without a connection, is held and then hands the focus on",
  async ({ failed, list }) => {
    const widthWas = widenToReadingPane();
    const pages = donePages(list);
    if (failed === "first read") pages.state.first = "down";
    const { queryClient, unmount } = renderInbox("/?show=done", { main: true });
    try {
      if (failed === "refresh") {
        await waitFor(() => expect(pages.listed()).toBe("51"));
        pages.state.first = "down";
        await act(() => queryClient.invalidateQueries({ queryKey: pages.queryKey }));
      }
      await waitFor(() => expect(pages.line()).toHaveTextContent("Dispatch is down"));
      pages.state.first = "loads";
      await retryWithoutConnection(pages.line, queryClient, pages.queryKey);
      expect(pages.listed()).toBe("51");
    } finally {
      onlineManager.setOnline(true);
      unmount();
      widthWas();
    }
  }
);

test.each(["answers", "dismissed threads"] as const)(
  "Retry of the %s in Done, pressed without a connection, can be pressed again when its read fails too",
  async (list) => {
    const widthWas = widenToReadingPane();
    const pages = donePages(list);
    const { queryClient, unmount } = renderInbox("/?show=done", { main: true });
    try {
      await waitFor(() => expect(pages.listed()).toBe("51"));
      pages.state.first = "down";
      await act(() => queryClient.invalidateQueries({ queryKey: pages.queryKey }));
      await waitFor(() => expect(pages.line()).toHaveTextContent("Dispatch is down"));
      const retry = within(pages.line() as HTMLElement).getByRole("button", { name: "Retry" });
      act(() => {
        onlineManager.setOnline(false);
        retry.focus();
      });
      await userEvent.keyboard("{Enter}");
      await waitFor(() => expect(retry).toHaveAttribute("aria-disabled", "true"));

      act(() => onlineManager.setOnline(true));
      await waitFor(() => expect(retry).not.toHaveAttribute("aria-disabled"));
      expect(pages.line()).toHaveTextContent("Dispatch is down");
      expect(document.activeElement).toBe(retry);

      pages.state.first = "loads";
      await userEvent.keyboard("{Enter}");
      await waitFor(() => expect(pages.line()).toBeNull());
    } finally {
      onlineManager.setOnline(true);
      unmount();
      widthWas();
    }
  }
);

test("Done narrowed to one agent says nothing of a failed refresh of the answers, their Agree marks and the dismissed threads, which it does not list", async () => {
  const widthWas = widenToReadingPane();
  const pages = donePages("answers");
  let shown = renderInbox("/?show=done");
  const client = shown.queryClient;
  const lines = () =>
    document.querySelectorAll(
      "[data-done-answers-failed], [data-done-dismissed-failed], [data-done-marks-failed]"
    ).length;
  try {
    await waitFor(() => expect(pages.listed()).toBe("51"));
    spyOn(api, "listMyThreadsV2").mockRejectedValue(new Error("Dispatch is down"));
    spyOn(api, "listMyAgreements").mockRejectedValue(new Error("Dispatch is down"));
    pages.state.first = "down";
    await act(() => client.invalidateQueries());
    await waitFor(() => expect(lines()).toBe(3));
    shown.unmount();

    shown = renderInbox("/?show=done&agent=session-1", { client });
    await waitFor(() => expect(client.isFetching()).toBe(0));
    await afterFrameAndTasks();
    expect(document.querySelector("[data-inbox-row]")).toBeNull();
    expect(lines()).toBe(0);
  } finally {
    shown.unmount();
    widthWas();
  }
});

test.each(["answers", "dismissed threads"] as const)(
  "Done narrowed to one agent offers no next page of the %s, which it does not list",
  async (list) => {
    const widthWas = widenToReadingPane();
    const pages = donePages(list);
    let shown = renderInbox("/?show=done");
    const client = shown.queryClient;
    try {
      await waitFor(() => expect(pages.listed()).toBe("51"));
      expect(screen.getByRole("button", { name: "Show more" })).toBeVisible();
      shown.unmount();

      shown = renderInbox("/?show=done&agent=session-1", { client });
      const emptyState = await screen.findByRole("region", { name: "Inbox empty state" });
      expect(screen.queryByRole("button", { name: "Show more" })).toBeNull();
      expect(emptyState).toHaveTextContent("Nothing matches these filters");
      expect(within(emptyState).getByRole("button", { name: "Clear filters" })).toBeVisible();
    } finally {
      shown.unmount();
      widthWas();
    }
  }
);

test("Retry of a failed refresh of the Agree marks, pressed without a connection, is held and then hands the focus on", async () => {
  doneReads({ answers: () => answersPage([answerEntry({ event_id: 101 })]) });
  const { queryClient, unmount } = renderInbox("/?show=done", { main: true });
  const line = () => document.querySelector<HTMLElement>("[data-done-marks-failed]");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-1"]));
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    const marks = spyOn(api, "listMyAgreements").mockRejectedValue(new Error("Dispatch is down"));
    await act(() => queryClient.invalidateQueries({ queryKey: myAgreementsKey }));
    await waitFor(() => expect(line()).toHaveTextContent("Dispatch is down"));
    marks.mockResolvedValue(NO_MARKS);
    await retryWithoutConnection(line, queryClient, myAgreementsKey);
  } finally {
    onlineManager.setOnline(true);
    unmount();
  }
});

test("Done narrowed to another person waits for the answers read before it says that nothing matches", async () => {
  const answers = Promise.withResolvers<MyAnswersResponse>();
  const listMyAnswers = doneReads({ answers: () => answers.promise });
  const { unmount } = renderInbox("/?show=done&assignee=bob");
  try {
    await waitFor(() => expect(listMyAnswers).toHaveBeenCalled());
    await afterFrameAndTasks();
    expect(screen.queryByText("Nothing matches these filters")).toBeNull();
    await act(async () =>
      answers.resolve(answersPage([answerEntry({ waiting_on_person: "bob" })]))
    );
    await waitFor(() => expect(rowIds()).toEqual(["ask-1"]));
    expect(screen.queryByText("Nothing matches these filters")).toBeNull();
  } finally {
    unmount();
  }
});

test("a narrowing that leaves the loaded page empty keeps Show more and says only what is loaded", async () => {
  const user = userEvent.setup();
  const firstPage = Array.from({ length: 50 }, (_, index) =>
    answerEntry({
      ask_id: `ask-${index}`,
      at: `2026-10-08T03:${String(59 - index).padStart(2, "0")}:00Z`,
      event_id: 1000 + index,
    })
  );
  const listMyAnswers = doneReads({ answers: () => answersPage(firstPage, 51, 0) });
  listMyAnswers.mockImplementation(
    answeringV2(async ({ offset }) =>
      offset === 0
        ? answersPage(firstPage, 51, 0)
        : answersPage(
            [
              answerEntry({
                ask_id: "ask-token",
                at: "2026-10-07T00:00:00Z",
                event_id: 2000,
                through_token: throughToken(["approve"]),
              }),
            ],
            51,
            50
          )
    )
  );
  restores.push(spyOn(api, "listAgents").mockResolvedValue([]));
  const { unmount } = renderInbox("/?show=done&answered_by=agent");
  try {
    const more = await waitFor(() => {
      const found = document.querySelector<HTMLElement>('[data-inbox-show-more="done"]');
      if (found === null) throw new Error("no Show more under the empty list");
      return found;
    });
    expect(rowIds()).toEqual([]);
    expect(screen.getByText("Nothing matches in what is loaded")).toBeTruthy();
    expect(screen.queryByText("Nothing matches these filters")).toBeNull();
    await user.click(more);
    await waitFor(() => expect(rowIds()).toEqual(["ask-token"]));
    expect(listMyAnswers).toHaveBeenLastCalledWith(
      { limit: 50, offset: 50 },
      expect.any(AbortSignal)
    );
    expect(document.querySelector('[data-inbox-show-more="done"]')).toBeNull();
  } finally {
    unmount();
  }
});

test.each<[string, "open" | "resolved", string]>([
  ["closed", "resolved", "Closed, so it can't be changed"],
  ["opened again", "open", "Open again: answer it from the Inbox"],
])(
  "an answer replaced and then %s reads Changed since in the record",
  async (_case, state, reason) => {
    const widthWas = widenToReadingPane();
    const holdAnswer: AskAnswer = {
      at: "2026-10-08T05:00:00Z",
      selected: ["Hold"],
      text: null,
      user: "alice",
    };
    doneReads({
      answers: () =>
        answersPage([
          answerEntry({
            answer: holdAnswer,
            ask_state: state,
            at: holdAnswer.at,
            current: false,
            event_id: 102,
          }),
          answerEntry({ ask_state: state, current: false, event_id: 101 }),
        ]),
    });
    restores.push(
      spyOn(api, "getAsk").mockResolvedValue(
        askRead(
          answeredQuestion(holdAnswer, {
            state,
            ...(state === "resolved"
              ? {
                  resolution: {
                    actor: { id: "session-1", kind: "session" },
                    at: "2026-10-08T06:00:00Z",
                    kind: "retracted",
                    reason: "Settled elsewhere.",
                  },
                }
              : {}),
          }),
          [SHIP_ANSWER, holdAnswer]
        )
      )
    );
    const { unmount } = renderInbox("/?show=done");
    try {
      const pane = await screen.findByTestId("inbox-pane");
      const entries = await waitFor(() => {
        const found = [
          ...pane.querySelectorAll<HTMLElement>(
            'li[data-answer-row="ask-1"][data-done-entry="answer"]'
          ),
        ];
        if (found.length !== 2) throw new Error(`${found.length} answers in the record`);
        return found;
      });
      const [newest, replaced] = entries as [HTMLElement, HTMLElement];
      expect(within(replaced).getByText("Changed since")).toBeTruthy();
      expect(within(newest).queryByText("Changed since")).toBeNull();
      expect(newest.querySelector('[data-done-entry-state="current"]')).toBeNull();
      expect(row("ask-1").querySelector("[data-done-unchangeable]")?.textContent).toBe(reason);
    } finally {
      unmount();
      widthWas();
    }
  }
);

test("below the split width `o` on a focused answered row opens the ask's own page, not its owner", async () => {
  const user = userEvent.setup();
  const assign = spyOn(window.location, "assign").mockImplementation(() => undefined);
  restores.push(assign);
  doneReads({ answers: () => answersPage([answerEntry()]) });
  const { unmount } = renderInbox("/?show=done");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-1"]));
    expect(within(row("ask-1")).getByRole("link", { name: /CORE-1/ })).toHaveAttribute(
      "href",
      "/issues/CORE-1"
    );
    row("ask-1").focus();
    await user.keyboard("o");
    expect(assign).toHaveBeenCalledWith("/issues/CORE-1/asks/ask-1");
    expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument();
  } finally {
    unmount();
  }
});

function pane(): HTMLElement {
  return screen.getByTestId("inbox-pane");
}

test("an answered ask whose thread is dismissed opens as its thread, and Change answer draws the form there until it closes, the saved answer listed beside it", async () => {
  const widthWas = widenToReadingPane();
  const user = userEvent.setup();
  doneReads({
    answers: () => answersPage([answerEntry({ event_id: 101 })]),
    dismissed: [
      dismissedAskThread("ask-1", "2026-10-08T02:00:00Z", { subject: "Which release path?" }),
    ],
  });
  restores.push(
    spyOn(api, "getAsk").mockResolvedValue(askRead(answeredQuestion(SHIP_ANSWER), [SHIP_ANSWER]))
  );
  const { unmount } = renderInbox("/?show=done");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["reply:ask-1"]));
    await waitFor(() => expect(pane().querySelector('[data-inbox-thread="ask-1"]')).not.toBeNull());
    expect(pane().getAttribute("aria-label")).toBe("Selected answered ask");
    expect(pane().querySelector('[data-inbox-pane-body="ask"]')).not.toBeNull();
    expect(pane().querySelector('[data-inbox-thread-body="ask"]')).not.toBeNull();
    expect(await within(pane()).findByText("Which release path?")).toBeInTheDocument();
    expect(pane().querySelector("[data-answer-card]")).toBeNull();
    expect(pane().querySelector('[data-done-record="ask-1"]')).toBeNull();
    expect(pane().querySelector("[data-done-act-line]")).not.toBeNull();
    const head = () => pane().querySelector("[data-ask-card-head]") as HTMLElement;
    await waitFor(() => expect(head()).not.toBeNull());
    expect(
      head().querySelector('[data-inbox-dismiss="reply:ask-1"]')?.getAttribute("aria-label")
    ).toBe("Move to Inbox: Which release path?");
    const thread = () => pane().querySelector('[data-inbox-thread="ask-1"]') as HTMLElement;
    const change = await within(thread()).findByRole("button", { name: "Change answer" });
    expect(within(pane()).getAllByRole("button", { name: "Change answer" })).toHaveLength(1);
    expect(pane().querySelector("[data-done-change]")).toBeNull();

    await user.click(change);
    expect(await within(thread()).findByRole("button", { name: "Save answer" })).toBeTruthy();
    const record = () => pane().querySelector<HTMLElement>('[data-done-record="ask-1"]');
    await expectSavedAnswerListed(record);
    const box = within(thread()).getByLabelText("Your answer");
    await user.clear(box);
    await user.type(box, "Wait a day.");
    await expectSavedAnswerListed(record);

    await user.click(within(thread()).getByRole("button", { name: "Cancel" }));
    await waitFor(() =>
      expect(within(pane()).queryByRole("button", { name: "Save answer" })).toBeNull()
    );
    expect(pane().querySelector('[data-inbox-thread="ask-1"]')).not.toBeNull();
    expect(within(pane()).getAllByRole("button", { name: "Change answer" })).toHaveLength(1);
    await waitFor(() => expect(record()).toBeNull());
  } finally {
    unmount();
    widthWas();
  }
});

function drawerCard(drawn: HTMLElement): HTMLElement {
  const [done, ...outside] = [...drawn.children];
  expect(outside).toHaveLength(0);
  expect(done?.hasAttribute("data-done-card")).toBe(true);
  const [card, ...beside] = [...(done as HTMLElement).children];
  expect(beside).toHaveLength(0);
  return card as HTMLElement;
}

function openLinks(drawn: HTMLElement): HTMLAnchorElement[] {
  return [...drawn.querySelectorAll<HTMLAnchorElement>("a")].filter((link) =>
    /^Open\b/.test(link.textContent ?? "")
  );
}

test("the drawer's card of an answered ask is one card: its one head band holds the row's checkbox, Move to Inbox and the one Open page, and the card holds the act line and no record that only repeats the result", async () => {
  const user = userEvent.setup();
  doneReads({
    answers: () =>
      answersPage([
        answerEntry({ event_id: 101 }),
        answerEntry({
          ask_id: "ask-plain",
          at: "2026-10-08T01:00:00Z",
          event_id: 103,
          question: "Ship the plain one?",
          ref: "/issues/CORE-1/asks/ask-plain",
        }),
      ]),
    dismissed: [
      dismissedAskThread("ask-1", "2026-10-08T04:00:00Z", { subject: "Which release path?" }),
    ],
  });
  restores.push(
    spyOn(api, "getAsk").mockImplementation(async (id) =>
      askRead(answeredQuestion(SHIP_ANSWER, { id }), [SHIP_ANSWER])
    )
  );
  const reads = answerThreadReads().mockResolvedValue(undefined);
  const { unmount } = renderInbox("/?show=done", { pane: false });
  try {
    await waitFor(() => expect(rowIds()).toEqual(["reply:ask-1", "ask-plain"]));
    for (const [id, askId] of [
      ["reply:ask-1", "ask-1"],
      ["ask-plain", "ask-plain"],
    ] as const) {
      const drawn = row(id);
      await within(drawn).findByRole("button", { name: "Change answer" });
      const card = drawerCard(drawn);
      const heads = card.querySelectorAll<HTMLElement>("[data-ask-card-head]");
      expect(heads).toHaveLength(1);
      const head = heads[0] as HTMLElement;
      expect(head.querySelector('[data-issue-unit="CORE-1"]')).toHaveAttribute(
        "href",
        "/issues/CORE-1"
      );
      expect(card.querySelector("[data-done-act-line]")).not.toBeNull();
      expect(card.querySelector(`[data-done-record="${askId}"]`)).toBeNull();
      const opens = openLinks(drawn);
      expect(opens.map((link) => link.getAttribute("href"))).toEqual([
        `/issues/CORE-1/asks/${askId}`,
      ]);
      expect(head.contains(opens[0] as HTMLElement)).toBe(true);
      expect(within(drawn).getAllByRole("button", { name: "Change answer" })).toHaveLength(1);
      expect(drawn.querySelector("[data-done-change]")).toBeNull();
    }

    const threaded = row("reply:ask-1");
    const threadHead = threaded.querySelector("[data-ask-card-head]") as HTMLElement;
    expect(threaded.querySelectorAll("[data-inbox-mark]")).toHaveLength(1);
    expect(threadHead.querySelector("[data-inbox-mark]")).not.toBeNull();
    expect(threaded.querySelectorAll('[data-inbox-dismiss="reply:ask-1"]')).toHaveLength(1);
    expect(
      threadHead.querySelector('[data-inbox-dismiss="reply:ask-1"]')?.getAttribute("aria-label")
    ).toBe("Move to Inbox: Which release path?");
    await user.click(within(drawerCard(threaded)).getByRole("button", { name: "Mark read" }));
    await waitFor(() => expect(reads).toHaveBeenCalledTimes(1));
    expect(reads.mock.calls[0]?.slice(0, 2)).toEqual([
      "ask-1",
      { read_through: "2026-10-12T00:00:00Z" },
    ]);

    const plain = row("ask-plain");
    expect(plain.querySelector("[data-inbox-mark]")).toBeNull();
    expect(plain.querySelector("[data-inbox-dismiss]")).toBeNull();
    expect(within(plain).queryByRole("button", { name: "Mark read" })).toBeNull();
  } finally {
    unmount();
  }
});

test("q and d act on the selected words of the card a Change answer opens, the focus outside it", async () => {
  const widthWas = widenToReadingPane();
  const user = userEvent.setup();
  doneReads({ answers: () => answersPage([answerEntry()]) });
  restores.push(
    spyOn(api, "getAsk").mockResolvedValue(askRead(answeredQuestion(SHIP_ANSWER), [SHIP_ANSWER]))
  );
  const { unmount } = renderInbox("/?show=done");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-1"]));
    await user.click(within(row("ask-1")).getByRole("button", { name: "Change answer" }));
    const pane = await screen.findByTestId("inbox-pane");
    const box = (await within(pane).findByLabelText("Your answer")) as HTMLTextAreaElement;
    const card = pane.querySelector<HTMLElement>('[data-answer-card="ask-1"]');
    if (card === null) throw new Error("Change answer opened no card");
    await waitFor(() => {
      const question = card.querySelector("[data-ask-question] .dispatch-markdown");
      if (question?.textContent !== "Which release path?") {
        throw new Error("the question's words have not rendered");
      }
    });
    const outside = screen.getByRole("button", { name: "History back" });
    act(() => outside.focus());
    expect(card.contains(document.activeElement)).toBe(false);
    selectWords(card, "[data-ask-question] .dispatch-markdown");
    const define = appKeymap.describe().find((key) => key.scope === "ask" && key.id === "define");
    expect(define).toEqual(expect.objectContaining({ enabled: true, keys: ["d"] }));
    await user.keyboard("q");
    await waitFor(() => expect(box.value).toBe("Go now.\n\n> Which release path?\n\n"));
  } finally {
    window.getSelection()?.removeAllRanges();
    unmount();
    widthWas();
  }
});

test.each([390, PHONE_LAYOUT_WIDTH])(
  "Done's answered reading view at %d px marks the displayed owner as first-screen content",
  async (width) => {
    const restoreViewport = setInboxViewport({ width });
    doneReads({ answers: () => answersPage([answerEntry()]) });
    restores.push(
      spyOn(api, "getAsk").mockResolvedValue(askRead(answeredQuestion(SHIP_ANSWER), [SHIP_ANSWER]))
    );
    const { unmount } = renderInbox("/?show=done&item=ask-1");
    try {
      const view = await screen.findByTestId("inbox-reading-view");
      const owner = await waitFor(() => {
        const heading = view.querySelector<HTMLElement>("[data-inbox-reading-title]");
        if (heading === null) throw new Error("Done's reading view has drawn no owner");
        return within(heading).getByText("CORE-1");
      });
      expect(owner).toHaveAttribute("elementtiming", "inbox-content");
    } finally {
      unmount();
      restoreViewport();
    }
  }
);

function answeredWithDismissedThread({ around = false }: { around?: boolean } = {}) {
  const thread = dismissedAskThread("ask-1", "2026-10-08T04:00:00Z");
  let dismissed: MyReplyRow[] = [thread];
  const other = (askId: string, at: string, eventId: number) =>
    answerEntry({ ask_id: askId, at, event_id: eventId, ref: `/issues/CORE-1/asks/${askId}` });
  const answers = around
    ? [
        other("ask-0", "2026-10-08T06:00:00Z", 100),
        answerEntry(),
        other("ask-2", "2026-10-08T01:00:00Z", 102),
      ]
    : [answerEntry()];
  restores.push(spyOn(api, "getInbox").mockResolvedValue([]));
  restores.push(
    spyOn(api, "listMyThreadsV2").mockImplementation(
      threadingV2(async () => dismissedPage(dismissed))
    )
  );
  restores.push(spyOn(api, "listMyAgreements").mockResolvedValue(NO_MARKS));
  restores.push(mockIssueReads());
  restores.push(spyOn(api, "listMyAnswersV2").mockResolvedValue(answersV2Of(answersPage(answers))));
  restores.push(
    spyOn(api, "getAsk").mockImplementation(async (id) =>
      askRead(answeredQuestion(SHIP_ANSWER, { id }), [SHIP_ANSWER])
    )
  );
  const listed = around
    ? { before: ["ask-0", "reply:ask-1", "ask-2"], after: ["ask-0", "ask-1", "ask-2"] }
    : { before: ["reply:ask-1"], after: ["ask-1"] };
  const reread = async (client: QueryClient) => {
    await act(async () => {
      await client.invalidateQueries();
    });
    await waitFor(() => expect(client.isFetching()).toBe(0));
  };
  return {
    listed: listed.after,
    back: async (client: QueryClient) => {
      dismissed = [];
      await reread(client);
    },
    dismiss: async (client: QueryClient) => {
      dismissed = [thread];
      await reread(client);
    },
    open: async (user: UserEvent) => {
      await waitFor(() => expect(rowIds()).toEqual(listed.before));
      await user.click(within(row("reply:ask-1")).getByRole("button", { name: "Change answer" }));
      const pane = await screen.findByTestId("inbox-pane");
      const box = await within(pane).findByLabelText("Your answer");
      expect(box).toHaveValue("Go now.");
      expect(within(pane).getByRole("button", { name: /^Move to Inbox/ })).toBeTruthy();
      return { box, pane };
    },
  };
}

async function typeAndLeave(user: UserEvent, box: HTMLElement): Promise<void> {
  await user.click(box);
  await user.keyboard("{End} Hold the rest.");
  act(() => box.blur());
}

function keptInDone(pane: HTMLElement, box: HTMLElement, listed: readonly string[] = ["ask-1"]) {
  expect(rowIds()).toEqual([...listed]);
  expect(screen.getByTestId("inbox-pane")).toBe(pane);
  expect(within(pane).getByLabelText("Your answer")).toBe(box);
  expect(within(pane).queryByRole("button", { name: /^Move to Inbox/ })).toBeNull();
  expect(screen.queryByText("This item left Done.")).toBeNull();
  expect(screen.queryByText("This item left your Inbox.")).toBeNull();
}

function focusCancel(pane: HTMLElement): HTMLElement {
  const cancel = within(pane).getByRole("button", { name: "Cancel" });
  act(() => cancel.focus());
  return cancel;
}

async function pressCancel(
  user: UserEvent,
  pane: HTMLElement,
  until: () => void,
  focused?: HTMLElement
): Promise<{ readonly cancel: boolean; readonly scrolls: WatchedScroll[] }> {
  const cancel = focused ?? focusCancel(pane);
  const scrolls: WatchedScroll[] = [];
  const stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
  try {
    await user.keyboard("{Enter}");
    await waitFor(until);
    await afterFrameAndTasks();
  } finally {
    stopWatching();
  }
  return { cancel: cancel.isConnected, scrolls };
}

function changeClosed(): void {
  expect(within(screen.getByTestId("inbox-pane")).queryByLabelText("Your answer")).toBeNull();
}

function heldChangeSave() {
  const saved = Promise.withResolvers<Ask>();
  const answerAsk = answerAskAnswers().mockImplementation(async () => saved.promise);
  restores.push(answerAsk);
  return {
    press: async (user: UserEvent, pane: HTMLElement): Promise<HTMLElement> => {
      const save = within(pane).getByRole("button", { name: "Save answer" });
      act(() => save.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
      return save;
    },
    land: async () => {
      saved.resolve(answeredQuestion({ ...SHIP_ANSWER, text: "Go now. Hold the rest." }));
      await saved.promise;
    },
  };
}

test("in Done, a row whose answer the reader is changing keeps the column and the changed words when its thread goes back into the Inbox, draws no Move to Inbox, and the page says nothing left", async () => {
  const width = widenToReadingPane();
  const user = userEvent.setup();
  const reads = answeredWithDismissedThread();
  const { queryClient, unmount } = renderInbox("/?show=done");
  try {
    const { box, pane } = await reads.open(user);
    await typeAndLeave(user, box);
    await reads.back(queryClient);
    keptInDone(pane, box);
    expect(box).toHaveValue("Go now. Hold the rest.");
  } finally {
    unmount();
    width();
  }
});

test("in Done, a row kept for a change of its answer lets the column move on once the reader cancels the change", async () => {
  const width = widenToReadingPane();
  const user = userEvent.setup();
  const reads = answeredWithDismissedThread();
  const { queryClient, unmount } = renderInbox("/?show=done");
  try {
    const { box, pane } = await reads.open(user);
    await typeAndLeave(user, box);
    await reads.back(queryClient);
    keptInDone(pane, box);

    await user.click(within(pane).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(address()).toBe("/?item=ask-1&show=done"));
    expect(within(screen.getByTestId("inbox-pane")).queryByLabelText("Your answer")).toBeNull();
  } finally {
    unmount();
    width();
  }
});

test("in Done, Cancel of a change pressed from the keyboard in a row kept for it hands the focus to the row now at its place and scrolls nothing", async () => {
  const width = widenToReadingPane();
  const user = userEvent.setup();
  const reads = answeredWithDismissedThread();
  const { queryClient, unmount } = renderInbox("/?show=done");
  try {
    const { box, pane } = await reads.open(user);
    await typeAndLeave(user, box);
    await reads.back(queryClient);
    keptInDone(pane, box);
    const { cancel, scrolls } = await pressCancel(user, pane, () =>
      expect(address()).toBe("/?item=ask-1&show=done")
    );
    expect({
      cancel,
      onRow: document.activeElement === row("ask-1"),
      scrolls,
    }).toEqual({ cancel: false, onRow: true, scrolls: [] });
  } finally {
    unmount();
    width();
  }
});

test.each([
  ["once the row is kept", false],
  ["while its row was listed", true],
] as const)(
  "in Done, Cancel of a change pressed from the keyboard in a row kept for it between two other rows, focused %s, hands the focus to the row the column moves to and scrolls nothing",
  async (_case, focusedListed) => {
    const width = widenToReadingPane();
    const user = userEvent.setup();
    const reads = answeredWithDismissedThread({ around: true });
    const { queryClient, unmount } = renderInbox("/?show=done");
    try {
      const { box, pane } = await reads.open(user);
      await typeAndLeave(user, box);
      const listedCancel = focusedListed ? focusCancel(pane) : undefined;
      await reads.back(queryClient);
      keptInDone(pane, box, reads.listed);
      if (listedCancel !== undefined) expect(listedCancel).toHaveFocus();
      const { cancel, scrolls } = await pressCancel(
        user,
        pane,
        () => expect(address()).toBe("/?item=ask-2&show=done"),
        listedCancel
      );
      expect({
        cancel,
        focused: document.activeElement?.getAttribute("data-inbox-row") ?? null,
        scrolls,
      }).toEqual({ cancel: false, focused: "ask-2", scrolls: [] });
    } finally {
      unmount();
      width();
    }
  }
);

test("in Done, Cancel of a change pressed from the keyboard in a listed row whose thread stays dismissed hands the focus to the card's Change answer and scrolls nothing", async () => {
  const width = widenToReadingPane();
  const user = userEvent.setup();
  const reads = answeredWithDismissedThread();
  const { unmount } = renderInbox("/?show=done");
  try {
    const { box, pane } = await reads.open(user);
    await typeAndLeave(user, box);
    const { cancel, scrolls } = await pressCancel(user, pane, changeClosed);
    expect({
      address: address(),
      cancel,
      onChangeAnswer: onChangeAnswer(),
      rows: rowIds(),
      scrolls,
    }).toEqual({
      address: "/?item=reply%3Aask-1&show=done",
      cancel: false,
      onChangeAnswer: true,
      rows: ["reply:ask-1"],
      scrolls: [],
    });
  } finally {
    unmount();
    width();
  }
});

test("in Done, Cancel of a change pressed from the keyboard in a row a written reply still keeps leaves the row in the column and hands the focus to the card's Change answer", async () => {
  const width = widenToReadingPane();
  const user = userEvent.setup();
  const reads = answeredWithDismissedThread();
  const { queryClient, unmount } = renderInbox("/?show=done");
  try {
    const { box, pane } = await reads.open(user);
    const reply = within(pane).getByRole("textbox", { name: "Reply" });
    await user.click(reply);
    await user.keyboard("Draft reply");
    await typeAndLeave(user, box);
    await reads.back(queryClient);
    keptInDone(pane, box);
    const { cancel } = await pressCancel(user, pane, changeClosed);
    const column = screen.getByTestId("inbox-pane");
    expect({
      address: address(),
      cancel,
      onChangeAnswer: onChangeAnswer(),
      reply: within(column).getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" }).value,
    }).toEqual({
      address: "/?item=reply%3Aask-1&show=done",
      cancel: false,
      onChangeAnswer: true,
      reply: "Draft reply",
    });
  } finally {
    act(() => {
      clearReplyDraft("ask-1", "Draft reply");
    });
    unmount();
    width();
  }
});

test("in Done, Cancel of a change pressed from the keyboard after Dispatch refused its Save, in a row kept for it, hands the focus to the row now at its place", async () => {
  const width = widenToReadingPane();
  const user = userEvent.setup();
  const reads = answeredWithDismissedThread();
  const answerAsk = answerAskAnswers().mockRejectedValue(
    new ApiError(409, { error: "Dispatch refused this answer." })
  );
  restores.push(answerAsk);
  const { queryClient, unmount } = renderInbox("/?show=done");
  try {
    const { box, pane } = await reads.open(user);
    await typeAndLeave(user, box);
    await reads.back(queryClient);
    keptInDone(pane, box);
    await user.click(within(pane).getByRole("button", { name: "Save answer" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    await within(pane).findByRole("alert");
    const { cancel } = await pressCancel(user, pane, () =>
      expect(address()).toBe("/?item=ask-1&show=done")
    );
    expect({
      cancel,
      onRow: document.activeElement === row("ask-1"),
    }).toEqual({ cancel: false, onRow: true });
  } finally {
    unmount();
    width();
  }
});

test("in Done, a change's Save pressed in a listed row that another page's Move to Inbox drops while the Save is out leaves the focus on the body once it lands, and scrolls nothing", async () => {
  const width = widenToReadingPane();
  const user = userEvent.setup();
  const reads = answeredWithDismissedThread();
  const saving = heldChangeSave();
  const { queryClient, unmount } = renderInbox("/?show=done");
  const scrolls: WatchedScroll[] = [];
  let stopWatching = () => {};
  try {
    const { box, pane } = await reads.open(user);
    await typeAndLeave(user, box);
    const save = await saving.press(user, pane);

    stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
    await reads.back(queryClient);
    keptInDone(pane, box);
    await act(async () => {
      expect(pressMadeIn(pane)).toBe(true);
      await saving.land();
    });
    await waitFor(changeClosed);
    await afterFrameAndTasks();
    expect({
      onBody: document.activeElement === document.body,
      save: save.isConnected,
      scrolls,
    }).toEqual({ onBody: true, save: false, scrolls: [] });
  } finally {
    stopWatching();
    unmount();
    width();
  }
});

test("in Done, a change's Save that lands after the reader pressed Agree leaves the focus where the swap put it, not on Change answer", async () => {
  const width = widenToReadingPane();
  const user = userEvent.setup();
  const reads = answeredWithDismissedThread();
  const saving = heldChangeSave();
  const agreed = Promise.withResolvers<never>();
  const agreements = answerAgreements().mockImplementation(async () => agreed.promise);
  restores.push(agreements);
  const { unmount } = renderInbox("/?show=done");
  try {
    const { box, pane } = await reads.open(user);
    await typeAndLeave(user, box);
    await saving.press(user, pane);
    const agree = within(pane).getByRole("button", { name: "Agree" });
    act(() => agree.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(agreements).toHaveBeenCalledTimes(1));
    await act(saving.land);
    await waitFor(changeClosed);
    await afterFrameAndTasks();
    expect({
      agree: agree.isConnected,
      onBody: document.activeElement === document.body,
      onChangeAnswer: onChangeAnswer(),
    }).toEqual({ agree: false, onBody: true, onChangeAnswer: false });
  } finally {
    unmount();
    width();
  }
});

test("in Done, a row once kept for a change and listed again follows its ask, with the focus, to the row another page's Move to Inbox moves it to after the change ends", async () => {
  const width = widenToReadingPane();
  const user = userEvent.setup();
  const reads = answeredWithDismissedThread({ around: true });
  const { queryClient, unmount } = renderInbox("/?show=done");
  try {
    const { box, pane } = await reads.open(user);
    await typeAndLeave(user, box);
    await reads.back(queryClient);
    keptInDone(pane, box, reads.listed);
    await reads.dismiss(queryClient);
    expect(rowIds()).toEqual(["ask-0", "reply:ask-1", "ask-2"]);
    await pressCancel(user, pane, () => expect(onChangeAnswer()).toBe(true));

    await reads.back(queryClient);
    await afterFrameAndTasks();
    expect({
      address: address(),
      focused: document.activeElement?.getAttribute("data-inbox-row") ?? null,
      rows: rowIds(),
    }).toEqual({ address: "/?item=ask-1&show=done", focused: "ask-1", rows: reads.listed });
  } finally {
    unmount();
    width();
  }
});

test("in Done, Change answer open with the focus in its box and nothing typed keeps the row when its thread goes back into the Inbox, and o lands in the box", async () => {
  const width = widenToReadingPane();
  const user = userEvent.setup();
  const reads = answeredWithDismissedThread();
  const { queryClient, unmount } = renderInbox("/?show=done");
  try {
    const { box, pane } = await reads.open(user);
    await user.click(box);
    const at = address();
    await reads.back(queryClient);
    keptInDone(pane, box);
    expect(box).toHaveFocus();

    await user.keyboard("{End}o");
    expect(box).toHaveValue("Go now.o");
    expect(box).toHaveFocus();
    expect(address()).toBe(at);

    await user.click(within(pane).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(address()).toBe("/?item=ask-1&show=done"));
  } finally {
    unmount();
    width();
  }
});

test("in Done, a change kept after its thread went back stays when the reader edits back to the recorded words, and a lands in the box with no agreement written", async () => {
  const width = widenToReadingPane();
  const user = userEvent.setup();
  const reads = answeredWithDismissedThread();
  const agreements = answerAgreements().mockImplementation(async () => ({ agreed: true }) as never);
  restores.push(agreements);
  const { queryClient, unmount } = renderInbox("/?show=done");
  try {
    const { box, pane } = await reads.open(user);
    await user.click(box);
    await user.keyboard("{End} Hold");
    await reads.back(queryClient);
    keptInDone(pane, box);

    await user.keyboard("{Backspace}{Backspace}{Backspace}{Backspace}{Backspace}");
    expect(box).toHaveValue("Go now.");
    keptInDone(pane, box);
    expect(box).toHaveFocus();

    await user.keyboard("a");
    expect(box).toHaveValue("Go now.a");
    expect(box).toHaveFocus();
    expect(agreements).not.toHaveBeenCalled();
  } finally {
    unmount();
    width();
  }
});

test("in Done, a change that only picks another option keeps the row and the pick when its thread goes back into the Inbox with the focus out of the form", async () => {
  const width = widenToReadingPane();
  const user = userEvent.setup();
  const reads = answeredWithDismissedThread();
  const { queryClient, unmount } = renderInbox("/?show=done");
  try {
    const { box, pane } = await reads.open(user);
    const hold = within(pane).getByRole("radio", { name: "Hold" });
    expect(hold).not.toBeChecked();
    await user.click(hold);
    expect(hold).toBeChecked();
    act(() => (document.activeElement as HTMLElement | null)?.blur());
    expect(document.activeElement).toBe(document.body);

    await reads.back(queryClient);
    keptInDone(pane, box);
    expect(within(pane).getByRole("radio", { name: "Hold" })).toBe(hold);
    expect(hold).toBeChecked();
    expect(box).toHaveValue("Go now.");
  } finally {
    unmount();
    width();
  }
});

function disappearingAnsweredRow(withThread = false) {
  let answers = [answerEntry()];
  let dismissed = withThread ? [dismissedAskThread("ask-1", "2026-10-08T04:00:00Z")] : [];
  restores.push(spyOn(api, "getInbox").mockResolvedValue([]));
  restores.push(
    spyOn(api, "listMyThreadsV2").mockImplementation(
      threadingV2(async () => dismissedPage(dismissed))
    )
  );
  restores.push(spyOn(api, "listMyAgreements").mockResolvedValue(NO_MARKS));
  restores.push(mockIssueReads());
  restores.push(
    spyOn(api, "listMyAnswersV2").mockImplementation(answeringV2(async () => answersPage(answers)))
  );
  restores.push(
    spyOn(api, "getAsk").mockResolvedValue(askRead(answeredQuestion(SHIP_ANSWER), [SHIP_ANSWER]))
  );
  return async (client: QueryClient) => {
    answers = [];
    dismissed = [];
    await act(async () => {
      await client.invalidateQueries();
    });
    await waitFor(() => expect(client.isFetching()).toBe(0));
  };
}

test.each([1440, 1024])(
  "in Done at %i px, an answered row with a reply draft keeps the pane and words when the answers read leaves it out",
  async (px) => {
    const width = setInboxViewport({ width: px });
    const user = userEvent.setup();
    const disappear = disappearingAnsweredRow();
    const { queryClient, unmount } = renderInbox("/?show=done&item=ask-1");
    try {
      const host = await waitFor(
        () => screen.queryByTestId("inbox-pane") ?? screen.getByTestId("inbox-reading-view")
      );
      const box = await within(host).findByRole("textbox", { name: "Reply" });
      await user.click(box);
      await user.keyboard("Draft reply");
      act(() => box.blur());
      await disappear(queryClient);
      expect(host.isConnected).toBe(true);
      expect(within(host).getByRole("textbox", { name: "Reply" })).toBe(box);
      expect(box).toHaveValue("Draft reply");
      expect(screen.getByText("This item left Done.")).toBeTruthy();
    } finally {
      unmount();
      width();
    }
  }
);

test.each([1440, 1024])(
  "in Done at %i px, an answered row with an empty focused reply keeps focus when the answers read leaves it out",
  async (px) => {
    const width = setInboxViewport({ width: px });
    const user = userEvent.setup();
    const disappear = disappearingAnsweredRow();
    const { queryClient, unmount } = renderInbox("/?show=done&item=ask-1");
    try {
      const host = await waitFor(
        () => screen.queryByTestId("inbox-pane") ?? screen.getByTestId("inbox-reading-view")
      );
      const box = await within(host).findByRole("textbox", { name: "Reply" });
      await user.click(box);
      const at = address();
      await disappear(queryClient);
      expect(host.isConnected).toBe(true);
      expect(within(host).getByRole("textbox", { name: "Reply" })).toBe(box);
      expect(box).toHaveFocus();
      await user.keyboard("o");
      expect(box).toHaveValue("o");
      expect(address()).toBe(at);
    } finally {
      unmount();
      width();
    }
  }
);

test("in Done, an answered row with a reply in flight stays when the answers read leaves it out", async () => {
  const width = widenToReadingPane();
  const user = userEvent.setup();
  const disappear = disappearingAnsweredRow(true);
  const response = Promise.withResolvers<Comment>();
  const send = answerIssueComments().mockReturnValue(response.promise);
  restores.push(send);
  const { queryClient, unmount } = renderInbox("/?show=done");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["reply:ask-1"]));
    const pane = await screen.findByTestId("inbox-pane");
    const box = await within(pane).findByRole("textbox", { name: "Reply" });
    await user.click(box);
    await user.keyboard("Draft reply");
    await user.click(within(pane).getByRole("button", { name: "Reply" }));
    await waitFor(() => expect(send).toHaveBeenCalledTimes(1));
    act(() => {
      expect(clearReplyDraft("ask-1", "Draft reply")).toBe(true);
      (document.activeElement as HTMLElement | null)?.blur();
    });
    await disappear(queryClient);
    expect(screen.getByTestId("inbox-pane")).toBe(pane);
    expect(within(pane).getByRole("button", { name: "Replying…" })).toBeTruthy();
  } finally {
    await act(async () => {
      response.reject(new Error("Request refused"));
      await response.promise.catch(() => {});
    });
    unmount();
    width();
  }
});

test.each([
  ["thread to ask, success", "reply:ask-1", "ask-1", true, false, "succeeds"],
  ["ask to thread, success", "ask-1", "reply:ask-1", false, true, "succeeds"],
  ["thread to ask, refusal", "reply:ask-1", "ask-1", true, false, "is refused"],
  ["ask to thread, refusal", "ask-1", "reply:ask-1", false, true, "is refused"],
] as const)(
  "in Done, %s when the row changes identity during a reply",
  async (_case, before, after, startsDismissed, endsDismissed, outcome) => {
    const width = widenToReadingPane();
    const user = userEvent.setup();
    let dismissed: MyReplyRow[] = startsDismissed
      ? [dismissedAskThread("ask-1", "2026-10-08T04:00:00Z")]
      : [];
    let answers = [answerEntry()];
    restores.push(spyOn(api, "getInbox").mockResolvedValue([]));
    restores.push(
      spyOn(api, "listMyThreadsV2").mockImplementation(
        threadingV2(async () => dismissedPage(dismissed))
      )
    );
    restores.push(spyOn(api, "listMyAgreements").mockResolvedValue(NO_MARKS));
    restores.push(mockIssueReads());
    restores.push(
      spyOn(api, "listMyAnswersV2").mockImplementation(
        answeringV2(async () => answersPage(answers))
      )
    );
    restores.push(
      spyOn(api, "getAsk").mockResolvedValue(askRead(answeredQuestion(SHIP_ANSWER), [SHIP_ANSWER]))
    );
    const response = Promise.withResolvers<Comment>();
    const send = answerIssueComments().mockReturnValue(response.promise);
    restores.push(send);
    const reply: Comment = {
      ...commentDeliveryFields(),
      anchor: null,
      ask_id: "ask-1",
      author: { id: "alice", kind: "user" },
      body: "Alias-spanning reply",
      created_at: "2026-10-12T03:00:00Z",
      edited_at: null,
      id: "comment-alias",
      issue_key: "CORE-1",
      reply_to: null,
      resolved: false,
      resolved_at: null,
      resolved_by: null,
      suggestion: null,
      turn: null,
    };
    const { queryClient, unmount } = renderInbox(`/?show=done&item=${encodeURIComponent(before)}`);
    try {
      const pane = await screen.findByTestId("inbox-pane");
      const box = await within(pane).findByRole("textbox", { name: "Reply" });
      await user.click(box);
      await user.keyboard("Alias-spanning reply");
      await user.click(within(pane).getByRole("button", { name: "Reply" }));
      await waitFor(() => expect(send).toHaveBeenCalledTimes(1));

      dismissed = endsDismissed ? [dismissedAskThread("ask-1", "2026-10-08T04:00:00Z")] : [];
      await act(async () => {
        await queryClient.invalidateQueries();
      });
      await waitFor(() => expect(rowIds()).toEqual([after]));
      await user.click(row(after));
      await waitFor(() =>
        expect(new URL(address(), "http://localhost").searchParams.get("item")).toBe(after)
      );
      const shown = screen.getByTestId("inbox-pane");
      expect(within(shown).getByRole("button", { name: "Replying…" })).toBeTruthy();

      answers = [];
      dismissed = [];
      act(() => {
        (document.activeElement as HTMLElement | null)?.blur();
      });
      await act(async () => {
        await queryClient.invalidateQueries();
      });
      await waitFor(() => expect(queryClient.isFetching()).toBe(0));
      await afterFrameAndTasks();
      expect(shown.isConnected).toBe(true);
      expect(within(shown).getByRole("button", { name: "Replying…" })).toBeTruthy();

      if (outcome === "succeeds") {
        await act(async () => {
          response.resolve(reply);
          await response.promise;
        });
        await waitFor(() => expect(screen.queryByTestId("inbox-pane")).toBeNull());
        expect(address()).toBe("/?show=done");
      } else {
        await act(async () => {
          response.reject(new ApiError(400, { error: "The reply was refused." }));
          await response.promise.catch(() => {});
        });
        expect(shown.isConnected).toBe(true);
        expect(within(shown).getByRole("textbox", { name: "Reply" })).toHaveValue(
          "Alias-spanning reply"
        );
        expect(await within(shown).findByRole("alert")).toBeTruthy();
      }
    } finally {
      response.resolve(reply);
      await response.promise.catch(() => {});
      unmount();
      width();
    }
  }
);

test.each([
  ["in the refusal's own commit", false],
  ["in the commit of the read that leaves it out", true],
])(
  "in Done, an answered row whose Reply Dispatch refuses %s keeps the pane, the words and the refusal",
  async (_case, together) => {
    const width = widenToReadingPane();
    const user = userEvent.setup();
    let answers = [answerEntry()];
    restores.push(spyOn(api, "getInbox").mockResolvedValue([]));
    restores.push(spyOn(api, "listMyThreadsV2").mockResolvedValue(threadsV2Of(dismissedPage([]))));
    restores.push(spyOn(api, "listMyAgreements").mockResolvedValue(NO_MARKS));
    restores.push(mockIssueReads());
    restores.push(
      spyOn(api, "listMyAnswersV2").mockImplementation(
        answeringV2(async () => answersPage(answers))
      )
    );
    restores.push(
      spyOn(api, "getAsk").mockResolvedValue(askRead(answeredQuestion(SHIP_ANSWER), [SHIP_ANSWER]))
    );
    const sent = Promise.withResolvers<Comment>();
    const reply = answerIssueComments().mockReturnValue(sent.promise);
    restores.push(reply);
    const leave = async (client: QueryClient) => {
      answers = [];
      await act(async () => {
        await client.invalidateQueries();
      });
      await waitFor(() => expect(client.isFetching()).toBe(0));
    };
    const { queryClient, unmount } = renderInbox("/?show=done&item=ask-1");
    try {
      const pane = await screen.findByTestId("inbox-pane");
      const box = await within(pane).findByRole("textbox", { name: "Reply" });
      await user.click(box);
      await user.keyboard("Raise it");
      await user.click(within(pane).getByRole("button", { name: "Reply" }));
      await waitFor(() => expect(reply).toHaveBeenCalledTimes(1));

      if (!together) {
        await leave(queryClient);
        expect(screen.getByTestId("inbox-pane")).toBe(pane);
        expect(screen.getByText("This item left Done.")).toBeTruthy();
      }
      await act(async () => {
        if (together) answers = [];
        sent.reject(new ApiError(400, { error: "Dispatch refused this reply." }));
        await sent.promise.catch(() => {});
        if (together) await queryClient.invalidateQueries();
      });
      await waitFor(() => expect(queryClient.isFetching()).toBe(0));
      await afterFrameAndTasks();

      expect(rowIds()).toEqual([]);
      expect(screen.getByTestId("inbox-pane")).toBe(pane);
      expect(within(pane).getByRole("alert").textContent).toContain("Dispatch refused this reply.");
      expect(within(pane).getByRole("textbox", { name: "Reply" })).toBe(box);
      expect(box).toHaveValue("Raise it");
      expect(screen.getByText("This item left Done.").getAttribute("role")).toBe("status");
    } finally {
      unmount();
      width();
    }
  }
);

function labeledAnswer(askId: string, labels: readonly string[], at: string): MyAnswerRow {
  return Object.assign(
    answerEntry({
      ask_id: askId,
      at,
      question: `Ship ${askId}?`,
      ref: `/issues/CORE-1/asks/${askId}`,
    }),
    { labels: [...labels] }
  );
}

function labeledDoneReads(rows: readonly MyAnswerRow[]) {
  restores.push(spyOn(api, "getInbox").mockResolvedValue([]));
  restores.push(spyOn(api, "listMyAgreements").mockResolvedValue(NO_MARKS));
  restores.push(mockIssueReads());
  restores.push(spyOn(api, "listAgents").mockResolvedValue([]));
  const threads = spyOn(api, "listMyThreadsV2").mockResolvedValue(threadsV2Of(dismissedPage([])));
  const answers = spyOn(api, "listMyAnswersV2").mockImplementation(
    answeringV2(async () => answersPage([...rows]))
  );
  restores.push(threads, answers);
  return { answers, threads };
}

test("in Done, an answer that the read under a label returned stays listed where the page's own letter rule would not match its label", async () => {
  const { answers } = labeledDoneReads([
    labeledAnswer("ask-far", ["release"], "2026-10-08T02:00:00Z"),
  ]);
  const { unmount } = renderInbox("/?show=done&label=ops");
  try {
    await waitFor(() =>
      expect(answers.mock.calls.map(([page]) => page?.label ?? [])).toContainEqual(["ops"])
    );
    await waitFor(() => expect(rowIds()).toEqual(["ask-far"]));
  } finally {
    unmount();
  }
});

test("in Done, picks past the reads' limit of labels stay off both reads and narrow the rows on the page", async () => {
  const picks = Array.from({ length: MAX_ISSUE_LABELS + 1 }, (_, at) => `label-${at + 1}`);
  const { answers, threads } = labeledDoneReads([
    labeledAnswer("ask-every", picks, "2026-10-08T02:00:00Z"),
    labeledAnswer("ask-short", picks.slice(0, MAX_ISSUE_LABELS), "2026-10-08T01:00:00Z"),
  ]);
  const { unmount } = renderInbox(
    `/?show=done&${picks.map((label) => `label=${label}`).join("&")}`
  );
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-every"]));
    const sent = [...answers.mock.calls, ...threads.mock.calls].map(([page]) => page?.label ?? []);
    expect(sent, "a read under the first picks").toContainEqual(picks.slice(0, MAX_ISSUE_LABELS));
    expect(
      sent.filter((labels) => labels.length > MAX_ISSUE_LABELS),
      "a read under more labels than the server takes"
    ).toEqual([]);
  } finally {
    unmount();
  }
});
