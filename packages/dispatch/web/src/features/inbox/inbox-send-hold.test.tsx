/**
 * The reader's own Answer and Reply in an Inbox, on the Inbox's own writes: each card is drawn
 * under the writes `Inbox` provides (`InboxAskWrites`, `useOutstandingAnswerWrites`) and under its
 * own Send's hold on the row the reader is on (`useInboxOwnSend`), and its Answer or Reply reads
 * them (`useInboxSendHold`). An Inbox Send holds its form from the press through the read of the
 * Inbox after it - its threads read again, and the ask's removal or closure, or its own reply in
 * the ask's thread (`readInboxAfterSend`) - and that read's bound ends the hold with its reason;
 * the busy word shows only while the write is out, on a form drawn again meanwhile too, and no
 * commit after the landing draws it. The Inbox's view is served by `serveListViews`, held and
 * projected into the Inbox's read as the Inbox page holds it.
 */
import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { onlineManager, useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { act, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useEffect, useRef, useState } from "react";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import {
  type Commits,
  type HeldNotifications,
  holdNotifications,
  recordCommits,
} from "../../__tests__/commits";
import { jump, onFakeClock, realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks, nextFrame } from "../../__tests__/frames";
import { heldNotDisabled } from "../../__tests__/held-press";
import { errorFrame, serveListViews } from "../../__tests__/live-socket-harness";
import { answerRegistry } from "../../__tests__/registry-states";
import { answerAskAnswers, answerIssueComments } from "../../__tests__/send-answers";
import { api } from "../../__tests__/shared-api";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, REQUEST_DEADLINE_MS, requestTimeoutMessage } from "../../api/client";
import { dismissedThreadsQuery, inboxThreadsQuery, myRepliesCountQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type {
  AnswerAskInput,
  Ask,
  Comment,
  CreateCommentInput,
  InboxRow,
  MyRepliesResponse,
} from "../../api/types";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { MentionComposer } from "../conversation/MentionComposer";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { replyRow } from "../threads/replies-fixture";
import { AskCard } from "./AskCard";
import { AskThread, type AskThreadQuery } from "./AskThread";
import { answerDraftsSignedIn } from "./answer-drafts";
import { answeredAsk, installAskCardApiMocks, renderCard, thread } from "./ask-card-fixture";
import { issueAsk } from "./inbox-fixture";
import { inboxQuery, useInboxView } from "./inbox-query";
import { type InboxListRow, rowId } from "./list-row";
import {
  AskAnswerWritesContext,
  AskClarificationWritesContext,
  AskDeclineWritesContext,
  AskReplyWritesContext,
  useOutstandingAnswerWrites,
} from "./outstanding-answers";
import { InboxOwnSendContext, useInboxOwnSend } from "./own-send-landing";
import type { PlacedRow } from "./pane-selection";
import { threadSendKey } from "./ThreadBody";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installAskCardApiMocks();

/** The Inbox's own Send's hold (`useInboxOwnSend`), as `Inbox` keeps it, with `subject` the row
 *  the reader is on, and the host it gives the forms of that row. `onLanded` hears each own Send
 *  the forms tell the host has landed. */
function OwnSendHold({
  children,
  onLanded,
  subject,
  viewStop,
}: {
  children: ReactNode;
  onLanded?: (askId: string) => void;
  subject: InboxListRow;
  viewStop?: () => HTMLElement | null;
}): ReactNode {
  const [, setReleased] = useState(0);
  const renders = useRef(0);
  renders.current += 1;
  const presented = useRef<readonly PlacedRow[]>([]);
  const ownSend = useInboxOwnSend({
    inInbox: () => true,
    presented,
    readsAdopted: true,
    release: () => setReleased((count) => count + 1),
    renders,
    retained: () => subject,
    shownId: rowId(subject),
    threads: subject.kind === "thread" ? [subject] : [],
    viewStop: () => viewStop?.() ?? null,
  });
  useEffect(() => ownSend.afterSelection());
  const host = ownSend.contextFor(subject);
  return (
    <InboxOwnSendContext
      value={{
        ...host,
        onAskSendLanded: (press, readBack) => {
          onLanded?.(press.ask.id);
          host.onAskSendLanded(press, readBack);
        },
      }}
    >
      {children}
    </InboxOwnSendContext>
  );
}

/** The writes `Inbox` draws its rows and its reading column under (`InboxAskWrites`), with its
 *  own Send's hold on `subject` (`OwnSendHold`), around `children`. */
function InboxWrites({
  children,
  onLanded,
  subject,
  viewStop,
}: {
  children: ReactNode;
  onLanded?: (askId: string) => void;
  subject: InboxListRow;
  viewStop?: () => HTMLElement | null;
}): ReactNode {
  const answers = useOutstandingAnswerWrites();
  const declines = useOutstandingAnswerWrites();
  const clarifications = useOutstandingAnswerWrites();
  const replies = useOutstandingAnswerWrites();
  return (
    <AskAnswerWritesContext value={answers}>
      <AskDeclineWritesContext value={declines}>
        <AskClarificationWritesContext value={clarifications}>
          <AskReplyWritesContext value={replies}>
            <OwnSendHold onLanded={onLanded} subject={subject} viewStop={viewStop}>
              {children}
            </OwnSendHold>
          </AskReplyWritesContext>
        </AskClarificationWritesContext>
      </AskDeclineWritesContext>
    </AskAnswerWritesContext>
  );
}

const inboxNotRefreshed = `The Inbox has not refreshed. ${requestTimeoutMessage(REQUEST_DEADLINE_MS)}.`;

/** The Inbox's read as the Inbox page holds it: its view, held (`useInboxView`), and the read the
 *  view's frames land in (`inboxQuery`). */
function InboxRead() {
  useInboxView();
  useQuery(inboxQuery());
  return null;
}

/** Draws `open`'s card in the Inbox's reading column, on the row the reader is on, picks or types
 *  an answer, and presses Answer with Enter. `answerAsk` is what Dispatch answers the answer's
 *  request with (`answerAskAnswers`). With `listed`, the Inbox's read is drawn beside the card,
 *  and the Inbox's view lists `open`'s row (`row`) until the test sends another frame (`views`). */
async function answerWithEnter(
  answerAsk: (id: string, input: AnswerAskInput) => Promise<Ask>,
  user: UserEvent,
  listed = false,
  Recorded?: Commits<null>["Recorded"],
  open = answeredAsk({ answer: null, state: "open" })
) {
  answerAskAnswers().mockImplementation((id, input) => answerAsk(id, input));
  const views = serveListViews();
  const row = issueAsk({ id: open.id });
  if (listed) views.inbox.serve([row]);
  const card = (
    <AskCard ask={open} getAskThread={async () => thread(open)} initialThread={thread(open)} />
  );
  const content = Recorded === undefined ? card : <Recorded host={null}>{card}</Recorded>;
  const subject: InboxListRow = { ask: row, kind: "ask" };
  const inbox = (showCard: boolean) => (
    <InboxWrites subject={subject}>
      <div data-testid="inbox-pane">
        {listed ? <InboxRead /> : null}
        {showCard ? content : null}
      </div>
    </InboxWrites>
  );
  const rendered = renderCard(
    inbox(true),
    new DispatchQueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    })
  );
  const { queryClient, view } = rendered;
  try {
    if ((open.options ?? []).length === 0) {
      await user.click(await view.findByLabelText("Your answer"));
      await user.paste("Ship it.");
    } else {
      await user.click(await view.findByRole("radio", { name: "Ship" }));
    }
    if (listed) expect(queryClient.getQueryData<InboxRow[]>(inboxQuery().queryKey)).toEqual([row]);
    const send = view.getByRole("button", { name: "Answer" }) as HTMLButtonElement;
    act(() => send.focus());
    await user.keyboard("{Enter}");
    return {
      ...rendered,
      row,
      send,
      setAnswerVisible: (visible: boolean) => rendered.rerender(inbox(visible)),
      views,
    };
  } catch (error) {
    view.unmount();
    throw error;
  }
}

test("the answer's Send comes back enabled with its error", async () => {
  const refused = Promise.withResolvers<Ask>();
  const { send, view } = await answerWithEnter(() => refused.promise, userEvent.setup());
  try {
    await waitFor(() => expect(heldNotDisabled(send, "Answer")).toBe(true));
    expect(send).toHaveFocus();

    refused.reject(new ApiError(400, { code: "ANSWER_INPUT", error: "The answer was refused" }));
    expect(await view.findByRole("alert")).toHaveTextContent("Could not save your answer.");
    expect(heldNotDisabled(send, "Answer")).toBe(false);
    expect(send).toHaveTextContent("Answer");
    expect(send).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("a press on the held Send sends nothing", async () => {
  const user = userEvent.setup();
  const out = Promise.withResolvers<Ask>();
  const sent: AnswerAskInput[] = [];
  const { send, view } = await answerWithEnter((_id, input) => {
    sent.push(input);
    return out.promise;
  }, user);
  try {
    await waitFor(() => expect(heldNotDisabled(send, "Answer")).toBe(true));
    await user.keyboard("{Enter}");
    await user.click(send);
    expect(heldNotDisabled(send, "Answer")).toBe(true);
    expect(send).toHaveFocus();
    expect(sent).toHaveLength(1);
  } finally {
    out.resolve(answeredAsk());
    view.unmount();
  }
});

test("a press on the held Send sends nothing once its answer has landed", async () => {
  const user = userEvent.setup();
  const out = Promise.withResolvers<Ask>();
  const sent: AnswerAskInput[] = [];
  const { send, view, views } = await answerWithEnter(
    (_id, input) => {
      sent.push(input);
      return out.promise;
    },
    user,
    true
  );
  try {
    await waitFor(() => expect(heldNotDisabled(send, "Answer")).toBe(true));
    expect(views.inbox.frames()).toBe(1);
    // A recorded answer without a response body leaves the form available to inspect.
    await act(async () => out.resolve(null as unknown as Ask));
    await waitFor(() => expect(send.textContent).toBe("Answer"));
    expect(views.inbox.frames()).toBe(1);
    expect(heldNotDisabled(send, "Answer")).toBe(true);
    expect(send).toHaveFocus();
    await user.keyboard("{Enter}");
    await user.click(send);
    expect(sent).toHaveLength(1);

    // Dispatch's frame for the answer: the ask it closed leaves the Inbox.
    await views.inbox.send([]);
    await waitFor(() => expect(heldNotDisabled(send, "Answer")).toBe(false));
    expect(views.inbox.frames()).toBe(2);
    expect(sent).toHaveLength(1);
  } finally {
    view.unmount();
  }
});

test.each(["before", "after"] as const)(
  "an Inbox Answer stays held through a priority-only frame %s its response",
  async (frameAt) => {
    const out = Promise.withResolvers<Ask>();
    const { queryClient, row, send, view, views } = await answerWithEnter(
      () => out.promise,
      userEvent.setup(),
      true
    );
    const reprioritized: InboxRow = { ...row, resolved_priority: 1 };
    try {
      await waitFor(() => expect(heldNotDisabled(send, "Answer")).toBe(true));
      if (frameAt === "before") await views.inbox.send([reprioritized]);
      await act(async () => out.resolve(null as unknown as Ask));
      await waitFor(() => expect(send.textContent).toBe("Answer"));
      if (frameAt === "after") await views.inbox.send([reprioritized]);
      await afterFrameAndTasks();
      expect(queryClient.getQueryData<InboxRow[]>(inboxQuery().queryKey)).toEqual([reprioritized]);
      expect(views.inbox.frames()).toBe(2);
      expect(heldNotDisabled(send, "Answer")).toBe(true);
      expect(send).toHaveFocus();

      await views.inbox.send([]);
      await waitFor(() => expect(heldNotDisabled(send, "Answer")).toBe(false));
      expect(views.inbox.frames()).toBe(3);
      expect(view.queryByText(inboxNotRefreshed)).not.toBeInTheDocument();
    } finally {
      view.unmount();
    }
  }
);

// An answer that landed is no unsent draft. The card the Inbox keeps drawn while it waits for
// Dispatch's frame for the answer, and until that frame drops the row, still reads Answer, from
// the pick beside the cleared words; when the card leaves the pick goes too, and the tab keeps no
// draft of the answered ask.
test("an answered ask's pick goes when its card leaves after the Inbox's read, and the card reads Answer until then", async () => {
  answerDraftsSignedIn("alice");
  const user = userEvent.setup();
  const out = Promise.withResolvers<Ask>();
  const kept = () => window.sessionStorage.getItem("dispatch.draft:answer:ask-1");
  const { send, setAnswerVisible, view, views } = await answerWithEnter(
    () => out.promise,
    user,
    true
  );
  try {
    await act(async () => out.resolve(null as unknown as Ask));
    await waitFor(() => expect(send.textContent).toBe("Answer"));
    expect(views.inbox.frames()).toBe(1);
    expect(heldNotDisabled(send, "Answer")).toBe(true);
    expect(kept()).not.toBeNull();

    // Dispatch's frame for the answer: the ask it closed leaves the Inbox.
    await views.inbox.send([]);
    await waitFor(() => expect(heldNotDisabled(send, "Answer")).toBe(false));
    expect(send.textContent).toBe("Answer");
    // The read the Inbox adopted drops the answered ask's row, and its card with it.
    act(() => setAnswerVisible(false));
    expect(kept()).toBeNull();
  } finally {
    view.unmount();
  }
});

test("words typed after a bodyless answer lands survive leaving and returning to the card", async () => {
  const user = userEvent.setup();
  const out = Promise.withResolvers<Ask>();
  const { send, setAnswerVisible, view, views } = await answerWithEnter(
    () => out.promise,
    user,
    true
  );
  try {
    await act(async () => out.resolve(null as unknown as Ask));
    await waitFor(() => expect(send.textContent).toBe("Answer"));
    await views.inbox.send([]);
    await waitFor(() => expect(heldNotDisabled(send, "Answer")).toBe(false));
    const box = view.getByLabelText("Your answer");
    await user.click(box);
    await user.type(box, "Words typed after landing");
    expect(box).toHaveValue("Words typed after landing");
    act(() => setAnswerVisible(false));
    act(() => setAnswerVisible(true));
    expect(view.getByLabelText("Your answer")).toHaveValue("Words typed after landing");
  } finally {
    view.unmount();
  }
});

// The reader moves to another row once the answer has landed and comes back before Dispatch's
// frame for it lands: the card is drawn anew, and the Inbox's own hold on the ask, which outlives
// the card, keeps its action at Answer, never an offer to ask back on an answered ask.
test("an Inbox Answer drawn again after its write landed and before the Inbox's read is adopted still reads Answer", async () => {
  const user = userEvent.setup();
  const out = Promise.withResolvers<Ask>();
  const { send, setAnswerVisible, view, views } = await answerWithEnter(
    () => out.promise,
    user,
    true
  );
  try {
    await act(async () => out.resolve(null as unknown as Ask));
    await waitFor(() => expect(send.textContent).toBe("Answer"));
    expect(views.inbox.frames()).toBe(1);
    act(() => setAnswerVisible(false));
    act(() => setAnswerVisible(true));
    const again = view.getByRole("button", { name: "Answer" });
    expect(again).not.toBe(send);
    expect(view.queryByRole("button", { name: "Ask back" })).toBeNull();
    await views.inbox.send([]);
  } finally {
    view.unmount();
  }
});

test("the answer's read hold, after the write lands, ends at the write deadline", async () => {
  jest.useFakeTimers();
  const out = Promise.withResolvers<Ask>();
  const { send, view, views } = await answerWithEnter(() => out.promise, userOnFakeClock(), true);
  try {
    await tick(20);
    expect(heldNotDisabled(send, "Answer")).toBe(true);
    await jump(5_000);
    await act(async () => out.resolve(null as unknown as Ask));
    await tick(20);
    expect(views.inbox.frames()).toBe(1);
    expect(heldNotDisabled(send, "Answer")).toBe(true);
    await jump(REQUEST_DEADLINE_MS - 1_000);
    expect(heldNotDisabled(send, "Answer")).toBe(true);
    expect(view.queryByText(inboxNotRefreshed)).not.toBeInTheDocument();
    await jump(1_000);
    expect(heldNotDisabled(send, "Answer")).toBe(false);
    expect(send).toHaveFocus();
    expect(view.getByText(inboxNotRefreshed)).toBeVisible();
    await views.inbox.send([]);
    await tick(20);
    expect(view.queryByText(inboxNotRefreshed)).not.toBeInTheDocument();
  } finally {
    view.unmount();
    realClock();
  }
});

test("an Inbox Answer remounted during its POST says Answering until the write succeeds", () =>
  onFakeClock(async () => {
    const post = Promise.withResolvers<Ask>();
    // A bodiless success leaves the form mounted to show its label during the read.
    const written = null as unknown as Ask;
    const user = userOnFakeClock();
    const open = answeredAsk({ answer: null, options: [], state: "open" });
    const sent: [string, AnswerAskInput][] = [];
    let button: HTMLButtonElement | undefined;
    let notifications: HeldNotifications | undefined;
    const commits = recordCommits<null>(() =>
      button?.isConnected ? (button.textContent ?? "") : ""
    );
    const {
      send: originalSend,
      setAnswerVisible,
      view,
      views,
    } = await answerWithEnter(
      (id, input) => {
        sent.push([id, input]);
        return post.promise;
      },
      user,
      true,
      commits.Recorded,
      open
    );
    try {
      await tick(20);
      expect(sent).toEqual([
        [open.id, { expected_edited_at: null, selected: [], text: "Ship it." }],
      ]);
      expect(view.getByRole("button", { name: "Answering…" })).toBe(originalSend);
      expect(views.inbox.frames()).toBe(1);

      setAnswerVisible(false);
      expect(originalSend).not.toBeInTheDocument();
      setAnswerVisible(true);
      const send = view.getByRole("button", { name: "Answering…" }) as HTMLButtonElement;
      const field = view.getByLabelText("Your answer") as HTMLTextAreaElement;
      button = send;
      expect(send).not.toBe(originalSend);
      expect(heldNotDisabled(send, "Answering…")).toBe(true);
      expect(field.readOnly).toBe(true);
      expect(field).toHaveValue("Ship it.");
      act(() => send.focus());
      await user.keyboard("{Enter}");
      await user.click(send);
      expect(sent).toHaveLength(1);

      const afterPost = commits.markAt(send, "finish-post");
      send.dispatchEvent(new Event("finish-post"));
      notifications = holdNotifications();
      await act(async () => post.resolve(written));
      await tick(20);
      expect(views.inbox.frames()).toBe(1);
      expect(view.getByRole("button", { name: "Answer" })).toBe(send);
      expect(heldNotDisabled(send, "Answer")).toBe(true);
      expect(field.readOnly).toBe(true);

      await views.inbox.send([]);
      expect(notifications.held()).toBeGreaterThan(0);
      notifications.tell();
      await tick(20);
      expect(field.readOnly).toBe(false);
      expect(view.getByRole("button", { name: "Answer" })).toBe(send);
      const labels = afterPost().map(({ drawn }) => drawn);
      expect(labels.length).toBeGreaterThan(0);
      expect(labels).toEqual(labels.map(() => "Answer"));
    } finally {
      notifications?.tell();
      view.unmount();
      await act(async () => post.resolve(written));
    }
  }));

test.each(["read completes", "read deadline expires"] as const)(
  "Inbox Answer keeps its normal label after success (%s)",
  (mode) =>
    onFakeClock(async () => {
      const post = Promise.withResolvers<Ask>();
      // A bodiless success leaves the button mounted while the Inbox reads again.
      const written = null as unknown as Ask;
      let button: HTMLButtonElement | undefined;
      let unmount: (() => void) | undefined;
      let notifications: HeldNotifications | undefined;
      // Each commit of the card: what Answer says, and whether it is held.
      const commits = recordCommits<null>(() =>
        button?.isConnected
          ? `${button.textContent ?? ""}${heldNotDisabled(button, "Answer") ? ", held" : ""}`
          : ""
      );
      try {
        const { send, view, views } = await answerWithEnter(
          () => post.promise,
          userOnFakeClock(),
          true,
          commits.Recorded
        );
        button = send;
        unmount = view.unmount;
        await tick(20);
        expect(view.getByRole("button", { name: "Answering…" })).toBe(send);
        expect(views.inbox.frames()).toBe(1);

        await act(async () => post.resolve(written));
        await tick(20);
        expect(views.inbox.frames()).toBe(1);
        expect(view.getByRole("button", { name: "Answer" })).toBe(send);
        expect(heldNotDisabled(send, "Answer")).toBe(true);

        const sinceLanded = commits.markAt(send, "end-read-hold");
        send.dispatchEvent(new Event("end-read-hold"));
        notifications = holdNotifications();
        if (mode === "read completes") {
          await views.inbox.send([]);
          expect(notifications.held()).toBeGreaterThan(0);
        } else {
          await jump(REQUEST_DEADLINE_MS);
        }
        notifications.tell();
        await tick(20);

        // The form stays held through the read and then through the Inbox's own wait for the row
        // it keeps (`settling`), which ends after the read hold does, and no commit after the
        // landing draws the busy word.
        const drawn = sinceLanded().map((commit) => commit.drawn);
        expect(drawn).toContain("Answer, held");
        expect(drawn.every((label) => label === "Answer" || label === "Answer, held")).toBe(true);
        expect(drawn.at(-1)).toBe("Answer");
        expect(heldNotDisabled(send, "Answer")).toBe(false);
      } finally {
        notifications?.tell();
        unmount?.();
        await act(async () => post.resolve(written));
      }
    })
);

/** A settled ask, whose thread takes a reply. */
const settledAsk = answeredAsk();

const ownReply: Comment = {
  anchor: null,
  ask_id: settledAsk.id,
  author: { id: "alice", kind: "user" },
  body: "Shipping it today.",
  created_at: "2026-10-08T02:00:00Z",
  edited_at: null,
  id: "reply-own",
  issue_key: "CORE-1",
  reply_to: null,
  resolved: false,
  resolved_at: null,
  resolved_by: null,
  suggestion: null,
  turn: null,
  ...commentDeliveryFields(),
};

const emptyReplies: MyRepliesResponse = {
  as_of: "2026-10-12T00:00:00Z",
  limit: 0,
  offset: 0,
  rows: [],
  total: 0,
};

/** What Dispatch answers a reply to the ask with (`answerIssueComments`), called with the ask's
 *  issue and the comment the reply posts. */
type ReplyAnswer = (issueKey: string, input: CreateCommentInput) => Promise<Comment>;

/** Draws an ask's thread in the Inbox's reading column with the Inbox's reads a Send reads again
 *  (`readInboxAfterSend`): its asks, as the Inbox's view's read holds them (`InboxRead`), its
 *  threads, and the replies reads beside them. The ask is the settled ask, on the row of its
 *  thread, which the view does not list; or, given `open`, that open ask, on its own row, which
 *  the view lists, its thread taking a reply as the approval request's does (`repliesWhileOpen`).
 *  `reads` counts the view's frames and the threads' reads. The first read of the threads answers
 *  at once, the second waits on `threadRead` and every later one on `followUp`. `outside`, where
 *  given, is drawn beside the Inbox, under none of its writes. `createReply` answers every reply
 *  to the ask that a composer posts, the Inbox's and the one `outside` draws alike. */
function renderInboxReply(
  createReply: ReplyAnswer,
  Recorded?: Commits<null>["Recorded"],
  outside?: ReactNode,
  open?: InboxRow
) {
  answerIssueComments().mockImplementation((issueKey, input) => createReply(issueKey, input));
  const views = serveListViews();
  if (open !== undefined) views.inbox.serve([open]);
  const threadRead = Promise.withResolvers<MyRepliesResponse>();
  const followUp = Promise.withResolvers<MyRepliesResponse>();
  let threadReads = 0;
  let dismissedReads = 0;
  let countReads = 0;
  const replied: string[] = [];
  function InboxReads() {
    useQuery({
      ...inboxThreadsQuery(),
      queryFn: () => {
        threadReads += 1;
        if (threadReads === 1) return Promise.resolve(emptyReplies);
        return threadReads === 2 ? threadRead.promise : followUp.promise;
      },
    });
    useInfiniteQuery({
      ...dismissedThreadsQuery(),
      queryFn: async () => {
        dismissedReads += 1;
        return emptyReplies;
      },
    });
    useQuery({
      ...myRepliesCountQuery(),
      queryFn: async () => {
        countReads += 1;
        return 0;
      },
    });
    return null;
  }
  const queryClient = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const ask: Ask = open ?? settledAsk;
  const askThread = { data: thread(ask) } as unknown as AskThreadQuery;
  const composer = (
    <AskThread ask={ask} order="oldest" repliesWhileOpen={open !== undefined} thread={askThread} />
  );
  const content = Recorded === undefined ? composer : <Recorded host={null}>{composer}</Recorded>;
  const subject: InboxListRow =
    open === undefined
      ? { kind: "thread", thread: replyRow(settledAsk.id, { kind: "ask" }) }
      : { ask: open, kind: "ask" };
  const inbox = (showReply: boolean) => (
    <>
      {outside}
      <InboxWrites onLanded={(askId) => replied.push(askId)} subject={subject}>
        <div data-testid="inbox-pane">
          <InboxRead />
          <InboxReads />
          {showReply ? content : null}
        </div>
      </InboxWrites>
    </>
  );
  const { rerender, view } = renderCard(inbox(true), queryClient);
  return {
    followUp,
    queryClient,
    reads: () => [views.inbox.frames(), threadReads],
    relatedReads: () => [dismissedReads, countReads],
    replied,
    threadRead,
    setReplyVisible: (visible: boolean) => rerender(inbox(visible)),
    view,
    views,
  };
}

// An answered ask has no row in the Inbox's view, so its Reply waits on no frame of it: on the
// Inbox's threads read alone, which no frame of the view stands in for.
test.each([false, true])(
  "an answered ask's Reply in an Inbox stays held until the Inbox is read again (recovered: %s)",
  async (recovered) => {
    const user = userEvent.setup();
    const sent: CreateCommentInput[] = [];
    const { reads, relatedReads, replied, threadRead, view } = renderInboxReply(
      async (_issue, input) => {
        sent.push(input);
        if (recovered) throw new ApiError(409, { code: "KEY_COMMITTED", error: "Already posted" });
        return { ...ownReply, body: input.body ?? "" };
      }
    );
    try {
      await waitFor(() => expect(reads()).toEqual([1, 1]));
      expect(relatedReads()).toEqual([1, 1]);
      const field = view.getByRole("textbox", { name: "Reply" }) as HTMLTextAreaElement;
      await user.click(field);
      await user.paste("Shipping it today.");
      const send = view.getByRole("button", { name: "Reply" }) as HTMLButtonElement;
      await user.click(send);
      await waitFor(() => expect(reads()).toEqual([1, 2]));
      await waitFor(() => expect(send.textContent).toBe("Reply"));
      expect(sent).toEqual([{ ask_id: settledAsk.id, body: "Shipping it today." }]);
      expect(replied).toEqual([settledAsk.id]);
      expect(heldNotDisabled(send, "Reply")).toBe(true);
      expect(send).toHaveFocus();
      expect(field.readOnly).toBe(true);
      await user.type(field, "More");
      expect(field).toHaveValue("");
      expect(field.readOnly).toBe(true);

      await act(async () => threadRead.resolve(emptyReplies));
      await waitFor(() => expect(field.readOnly).toBe(false));
      await user.type(field, "More");
      expect(field).toHaveValue("More");
      expect(heldNotDisabled(send, "Reply")).toBe(false);
      expect(sent).toHaveLength(1);
      expect(reads()).toEqual([1, 2]);
      expect(relatedReads()).toEqual([2, 2]);
    } finally {
      view.unmount();
    }
  }
);

test("an answered ask's Reply in an Inbox is held no longer at the write deadline", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const landing = Promise.withResolvers<Comment>();
  const { reads, threadRead, view } = renderInboxReply(() => landing.promise);
  try {
    await tick(20);
    expect(reads()).toEqual([1, 1]);
    const field = view.getByRole("textbox", { name: "Reply" }) as HTMLTextAreaElement;
    await user.click(field);
    await user.paste("Shipping it today.");
    const send = view.getByRole("button", { name: "Reply" }) as HTMLButtonElement;
    await user.click(send);
    await tick(20);
    expect(heldNotDisabled(send, "Reply")).toBe(true);
    await jump(5_000);
    await act(async () => landing.resolve(ownReply));
    await tick(500);
    expect(reads()).toEqual([1, 2]);
    expect(field.readOnly).toBe(true);
    expect(send).toHaveFocus();

    await jump(REQUEST_DEADLINE_MS - 1_000);
    expect(field.readOnly).toBe(true);
    expect(view.queryByText(inboxNotRefreshed)).not.toBeInTheDocument();
    await jump(1_000);
    expect(field.readOnly).toBe(false);
    expect(view.getByText(inboxNotRefreshed)).toBeVisible();
    await tick(20);
    expect(view.getByText(inboxNotRefreshed)).toBeVisible();
    await act(async () => threadRead.resolve(emptyReplies));
    await tick(20);
    expect(view.queryByText(inboxNotRefreshed)).not.toBeInTheDocument();
  } finally {
    view.unmount();
    realClock();
  }
});

test("an Inbox Reply remounted during its POST says Replying until the write succeeds", () =>
  onFakeClock(async () => {
    const post = Promise.withResolvers<Comment>();
    const user = userOnFakeClock();
    const sent: CreateCommentInput[] = [];
    let button: HTMLButtonElement | undefined;
    let notifications: HeldNotifications | undefined;
    const commits = recordCommits<null>(() =>
      button?.isConnected ? (button.textContent ?? "") : ""
    );
    const { reads, setReplyVisible, threadRead, view } = renderInboxReply((_issue, input) => {
      sent.push(input);
      return post.promise;
    }, commits.Recorded);
    try {
      await tick(20);
      const originalField = view.getByRole("textbox", { name: "Reply" });
      await user.click(originalField);
      await user.paste("Shipping it today.");
      const originalSend = view.getByRole("button", { name: "Reply" });
      await user.click(originalSend);
      await tick(20);
      expect(sent).toEqual([{ ask_id: settledAsk.id, body: "Shipping it today." }]);
      expect(view.getByRole("button", { name: "Replying…" })).toBe(originalSend);

      setReplyVisible(false);
      expect(originalSend).not.toBeInTheDocument();
      setReplyVisible(true);
      const send = view.getByRole("button", { name: "Replying…" }) as HTMLButtonElement;
      const field = view.getByRole("textbox", { name: "Reply" }) as HTMLTextAreaElement;
      button = send;
      expect(send).not.toBe(originalSend);
      expect(heldNotDisabled(send, "Replying…")).toBe(true);
      expect(field.readOnly).toBe(true);

      const afterPost = commits.markAt(send, "finish-post");
      send.dispatchEvent(new Event("finish-post"));
      notifications = holdNotifications();
      await act(async () => post.resolve(ownReply));
      await tick(20);
      expect(reads()).toEqual([1, 2]);
      expect(view.getByRole("button", { name: "Reply" })).toBe(send);
      expect(heldNotDisabled(send, "Reply")).toBe(true);
      expect(field.readOnly).toBe(true);

      await act(async () => threadRead.resolve(emptyReplies));
      expect(notifications.held()).toBeGreaterThan(0);
      notifications.tell();
      await tick(20);
      expect(field.readOnly).toBe(false);
      expect(view.getByRole("button", { name: "Reply" })).toBe(send);
      const labels = afterPost().map(({ drawn }) => drawn);
      expect(labels.length).toBeGreaterThan(0);
      expect(labels).toEqual(labels.map(() => "Reply"));
    } finally {
      notifications?.tell();
      view.unmount();
      await act(async () => {
        post.resolve(ownReply);
        threadRead.resolve(emptyReplies);
      });
    }
  }));

test.each(["read completes", "read deadline expires"] as const)(
  "Inbox Reply keeps its normal label after success (%s)",
  (mode) =>
    onFakeClock(async () => {
      const post = Promise.withResolvers<Comment>();
      const user = userOnFakeClock();
      let send: HTMLButtonElement | undefined;
      let notifications: HeldNotifications | undefined;
      // Each commit of the composer: what Reply says, and whether its box is held. Reply itself is
      // `aria-disabled` once the landing empties the box, which refuses it.
      const commits = recordCommits<null>(() => {
        if (send?.isConnected !== true) return "";
        const held = send.closest("form")?.querySelector("textarea")?.readOnly === true;
        return `${send.textContent ?? ""}${held ? ", held" : ""}`;
      });
      const { reads, threadRead, view } = renderInboxReply(() => post.promise, commits.Recorded);
      try {
        await tick(20);
        expect(reads()).toEqual([1, 1]);
        const field = view.getByRole("textbox", { name: "Reply" }) as HTMLTextAreaElement;
        await user.click(field);
        await user.paste("Shipping it today.");
        send = view.getByRole("button", { name: "Reply" }) as HTMLButtonElement;
        await user.click(send);
        await tick(20);
        expect(view.getByRole("button", { name: "Replying…" })).toBe(send);

        await act(async () => post.resolve(ownReply));
        await tick(20);
        expect(reads()).toEqual([1, 2]);
        expect(view.getByRole("button", { name: "Reply" })).toBe(send);
        expect(field.readOnly).toBe(true);

        const sinceLanded = commits.markAt(send, "end-read-hold");
        send.dispatchEvent(new Event("end-read-hold"));
        notifications = holdNotifications();
        if (mode === "read completes") {
          await act(async () => threadRead.resolve(emptyReplies));
          expect(notifications.held()).toBeGreaterThan(0);
        } else {
          await jump(REQUEST_DEADLINE_MS);
        }
        notifications.tell();
        await tick(20);

        // The form stays held through the read and then through the Inbox's own wait for the rows
        // it keeps (`settling`), which ends after the read hold does, and no commit after the
        // landing draws the busy word.
        const drawn = sinceLanded().map((commit) => commit.drawn);
        expect(drawn).toContain("Reply, held");
        expect(drawn.every((label) => label === "Reply" || label === "Reply, held")).toBe(true);
        expect(drawn.at(-1)).toBe("Reply");
        expect(field.readOnly).toBe(false);
      } finally {
        notifications?.tell();
        view.unmount();
        await act(async () => {
          post.resolve(ownReply);
          threadRead.resolve(emptyReplies);
        });
      }
    })
);

test.each(["initial Send", "retry via Send"] as const)(
  "an Inbox composer reply keeps its press through agent-state preparation and the write (%s)",
  (mode) =>
    onFakeClock(async () => {
      const retry = mode === "retry via Send";
      const user = userOnFakeClock();
      const { listAgents, listAgentStates: states, views } = answerRegistry([]);
      views.agents.hold();
      const post = Promise.withResolvers<Comment>();
      let writePress: WritePress = null;
      const createComment = spyOn(api, "createComment").mockImplementation(() => {
        writePress = pressOfWrite();
        return post.promise;
      });
      if (retry) {
        createComment.mockRejectedValueOnce(
          new ApiError(400, { code: "COMMENT_INPUT", error: "The reply was refused" })
        );
      }
      const parent = "preparing-reply";
      const subject: InboxListRow = { kind: "thread", thread: replyRow(parent) };
      function Reply() {
        const [landed, setLanded] = useState(false);
        const next = useRef<HTMLButtonElement>(null);
        return (
          <InboxWrites subject={subject} viewStop={() => next.current}>
            <div data-testid="inbox-pane">
              {landed ? null : (
                <MentionComposer
                  box="inbox-thread-reply"
                  inline
                  kind="comment"
                  mutationKey={threadSendKey(parent)}
                  onClose={() => {}}
                  onSent={() => setLanded(true)}
                  owner={{ issueKey: "CORE-1", kind: "issue" }}
                  replyTo={{
                    actor: { id: "alice", kind: "user" },
                    excerpt: "Please take a look.",
                    id: parent,
                    parentKind: "comment",
                  }}
                  standing
                />
              )}
            </div>
            <button ref={next} type="button">
              Next thread
            </button>
          </InboxWrites>
        );
      }
      const { view } = renderCard(<Reply />);
      try {
        const field = view.getByRole("textbox", { name: "Reply" }) as HTMLTextAreaElement;
        const send = view.getByRole("button", { name: "Send" }) as HTMLButtonElement;
        let refusedPress: WritePress = null;
        if (retry) {
          await user.click(field);
          await user.paste("Shipping it today.");
          await user.click(send);
          refusedPress = pressOfWrite();
          await tick(20);
          expect(view.getByRole("alert")).toHaveTextContent("The reply was refused");
          expect(view.getByRole("button", { name: "Retry" })).toBeVisible();
          expect(field.readOnly).toBe(false);
          await act(nextFrame);
          await tick(20);
          expect(pressOfWrite()).toBeNull();
          expect(states).not.toHaveBeenCalled();
          expect(listAgents).not.toHaveBeenCalled();
          expect(views.agents.subscribes()).toEqual([]);
        }
        await user.click(field);
        await user.paste("[@Planner](dispatch://agent/preparing-planner) please look.");
        const body = field.value;
        // Keep the recipient's capabilities unknown through Send, even before the draft rests.
        await user.click(send);
        const press = pressOfWrite();
        expect(press).not.toBeNull();
        if (retry) expect(press).not.toBe(refusedPress);
        expect(views.agents.subscribes().map(({ view }) => view)).toContainEqual({
          kind: "agents",
          all: true,
        });
        expect(states).not.toHaveBeenCalled();
        expect(listAgents).not.toHaveBeenCalled();
        expect(createComment).toHaveBeenCalledTimes(retry ? 1 : 0);
        expect(field.readOnly).toBe(true);
        expect(heldNotDisabled(send, "Send")).toBe(true);
        expect(send).toHaveFocus();
        await act(nextFrame);
        await tick(200);
        expect(pressOfWrite()).toBe(press);

        views.agents.serve([
          {
            capabilities: ["aside"],
            dir: "/workspaces/planner",
            host: "host-a",
            last_activity: null,
            last_seen: Date.now(),
            machine_id: "host-a",
            open_asks: 0,
            roles: [],
            session_id: "preparing-planner",
            state: "live",
            title: "Planner",
          },
        ]);
        await views.agents.release();
        await tick(20);
        expect(createComment).toHaveBeenLastCalledWith(
          "CORE-1",
          { body, delivery: "aside", reply_to: parent },
          expect.objectContaining({ key: expect.any(String) })
        );
        // The capture runs in the write's mock, which control-flow narrowing does not follow.
        expect(writePress as WritePress).toBe(press);
        expect(heldNotDisabled(send, "Send")).toBe(true);
        expect(field.readOnly).toBe(true);
        expect(send).toHaveFocus();
        await act(nextFrame);
        await tick(200);
        expect(pressOfWrite()).toBe(press);

        await act(async () => post.resolve({ ...ownReply, ask_id: null, body, reply_to: parent }));
        await tick(20);
        expect(field).not.toBeInTheDocument();
        expect(view.getByRole("button", { name: "Next thread" })).toHaveFocus();
        expect(createComment).toHaveBeenCalledTimes(retry ? 2 : 1);
      } finally {
        view.unmount();
        await act(async () => {
          post.resolve(ownReply);
        });
        states.mockRestore();
        listAgents.mockRestore();
        createComment.mockRestore();
      }
    })
);

test("the Inbox Reply waits for an offline read and its queued follow-up", async () => {
  const user = userEvent.setup();
  const wasOnline = onlineManager.isOnline();
  const { followUp, queryClient, reads, replied, threadRead, view } = renderInboxReply(
    async () => ownReply
  );
  const queryKey = inboxThreadsQuery().queryKey;
  try {
    await waitFor(() => expect(reads()).toEqual([1, 1]));
    await waitFor(() => expect(queryClient.getQueryState(queryKey)?.fetchStatus).toBe("idle"));
    act(() => {
      onlineManager.setOnline(false);
      void queryClient.refetchQueries({ queryKey });
    });
    expect(queryClient.getQueryState(queryKey)?.fetchStatus).toBe("paused");

    const field = view.getByRole("textbox", { name: "Reply" }) as HTMLTextAreaElement;
    await user.click(field);
    await user.paste("Shipping it today.");
    const send = view.getByRole("button", { name: "Reply" }) as HTMLButtonElement;
    await user.click(send);
    await waitFor(() => expect(replied).toEqual([settledAsk.id]));
    expect(send).toHaveFocus();
    expect(field.readOnly).toBe(true);
    expect(reads()).toEqual([1, 1]);

    await act(async () => onlineManager.setOnline(true));
    await waitFor(() => expect(reads()).toEqual([1, 2]));
    await act(async () => threadRead.resolve(emptyReplies));
    await waitFor(() => expect(reads()).toEqual([1, 3]));
    expect(heldNotDisabled(send, "Reply")).toBe(true);
    expect(send).toHaveFocus();
    await act(async () => followUp.resolve(emptyReplies));
    await waitFor(() => expect(field.readOnly).toBe(false));
    expect(reads()).toEqual([1, 3]);
  } finally {
    view.unmount();
    onlineManager.setOnline(wasOnline);
  }
});

/** An open ask the Inbox's view lists, whose thread takes a reply (`renderInboxReply`'s `open`),
 *  and the reader's reply on it, which Dispatch takes. */
const openAsk = issueAsk({ id: "ask-open", question: "Ship it?" });
const replyOnOpen: Comment = { ...ownReply, ask_id: openAsk.id };

/** `openAsk`'s row after the reader's reply: the thread contains it and it is the last reply. */
const repliedTo: InboxRow = {
  ...openAsk,
  last_reply: { author: { id: "alice", kind: "user" }, created_at: replyOnOpen.created_at },
  thread: { ...openAsk.thread, replies: [replyOnOpen] },
};

/** Types a reply in the open ask's thread and presses Reply, its write out, the Inbox's threads
 *  read after it answering at once. */
async function replyOnOpenAsk(user: UserEvent, post: Promise<Comment>) {
  const drawn = renderInboxReply(() => post, undefined, undefined, openAsk);
  const { reads, threadRead, view } = drawn;
  await waitFor(() => expect(reads()).toEqual([1, 1]));
  threadRead.resolve(emptyReplies);
  const field = view.getByRole("textbox", { name: "Reply" }) as HTMLTextAreaElement;
  await user.click(field);
  await user.paste("Shipping it today.");
  const send = view.getByRole("button", { name: "Reply" }) as HTMLButtonElement;
  await user.click(send);
  await waitFor(() => expect(send.textContent).toBe("Replying…"));
  return { ...drawn, field, send };
}

// A reply's ID in the open ask's thread proves that the Inbox includes it. Its frame can come
// after the write's answer, so Reply stays held until that frame and the Inbox's threads read.
test("an Inbox Reply on an open ask stays held after its landing until a frame shows its own reply in the ask's thread", async () => {
  const user = userEvent.setup();
  const post = Promise.withResolvers<Comment>();
  const { field, reads, replied, send, view, views } = await replyOnOpenAsk(user, post.promise);
  try {
    await act(async () => post.resolve(replyOnOpen));
    await waitFor(() => expect(replied).toEqual([openAsk.id]));
    await waitFor(() => expect(reads()).toEqual([1, 2]));
    await afterFrameAndTasks();
    expect(send.textContent).toBe("Reply");
    expect(field.readOnly).toBe(true);
    expect(send).toHaveFocus();

    await views.inbox.send([repliedTo]);
    await waitFor(() => expect(field.readOnly).toBe(false));
    expect(view.queryByText(inboxNotRefreshed)).not.toBeInTheDocument();
    expect(reads()).toEqual([2, 2]);
    expect(send).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test.each(["before", "after"] as const)(
  "an Inbox Reply stays held through a priority-only frame %s its response",
  async (frameAt) => {
    const post = Promise.withResolvers<Comment>();
    const { field, queryClient, reads, replied, send, view, views } = await replyOnOpenAsk(
      userEvent.setup(),
      post.promise
    );
    const reprioritized: InboxRow = { ...openAsk, resolved_priority: 1 };
    try {
      if (frameAt === "before") await views.inbox.send([reprioritized]);
      await act(async () => post.resolve(replyOnOpen));
      await waitFor(() => expect(replied).toEqual([openAsk.id]));
      await waitFor(() => expect(send.textContent).toBe("Reply"));
      if (frameAt === "after") await views.inbox.send([reprioritized]);
      await afterFrameAndTasks();
      expect(queryClient.getQueryData<InboxRow[]>(inboxQuery().queryKey)).toEqual([reprioritized]);
      expect(reads()).toEqual([2, 2]);
      expect(field.readOnly).toBe(true);
      expect(send).toHaveFocus();

      await views.inbox.send([{ ...repliedTo, resolved_priority: 1 }]);
      await waitFor(() => expect(field.readOnly).toBe(false));
      expect(reads()).toEqual([3, 2]);
      expect(view.queryByText(inboxNotRefreshed)).not.toBeInTheDocument();
      expect(send).toHaveFocus();
    } finally {
      view.unmount();
    }
  }
);

test("an Inbox Reply ignores another person's reply and finds its own even when it is not newest", async () => {
  const post = Promise.withResolvers<Comment>();
  const { field, queryClient, reads, send, view, views } = await replyOnOpenAsk(
    userEvent.setup(),
    post.promise
  );
  const other: Comment = {
    ...replyOnOpen,
    author: { id: "bob", kind: "user" },
    body: "I will check it too.",
    created_at: "2026-10-08T02:01:00Z",
    id: "reply-other",
  };
  const withOtherReply: InboxRow = {
    ...openAsk,
    last_reply: { author: other.author, created_at: other.created_at },
    thread: { ...openAsk.thread, replies: [other] },
  };
  try {
    await act(async () => post.resolve(replyOnOpen));
    await waitFor(() => expect(reads()).toEqual([1, 2]));
    await views.inbox.send([withOtherReply]);
    await afterFrameAndTasks();
    expect(queryClient.getQueryData<InboxRow[]>(inboxQuery().queryKey)).toEqual([withOtherReply]);
    expect(send.textContent).toBe("Reply");
    expect(field.readOnly).toBe(true);
    expect(send).toHaveFocus();

    await views.inbox.send([
      {
        ...withOtherReply,
        thread: { ...withOtherReply.thread, replies: [replyOnOpen, other] },
      },
    ]);
    await waitFor(() => expect(field.readOnly).toBe(false));
    expect(reads()).toEqual([3, 2]);
    expect(view.queryByText(inboxNotRefreshed)).not.toBeInTheDocument();
    expect(send).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test.each([false, true])(
  "a bodyless Inbox Reply success stays held through reply frames until its ask leaves (recovered: %s)",
  async (recovered) => {
    const post = Promise.withResolvers<Comment>();
    const { field, reads, replied, send, view, views } = await replyOnOpenAsk(
      userEvent.setup(),
      post.promise
    );
    try {
      await act(async () => {
        if (recovered) {
          post.reject(new ApiError(409, { code: "KEY_COMMITTED", error: "Already posted" }));
        } else {
          post.resolve(null as unknown as Comment);
        }
      });
      await waitFor(() => expect(replied).toEqual([openAsk.id]));
      await waitFor(() => expect(reads()).toEqual([1, 2]));
      await views.inbox.send([repliedTo]);
      await afterFrameAndTasks();
      expect(send.textContent).toBe("Reply");
      expect(field.readOnly).toBe(true);
      expect(send).toHaveFocus();

      await views.inbox.send([]);
      await waitFor(() => expect(field.readOnly).toBe(false));
      expect(reads()).toEqual([3, 2]);
      expect(view.queryByText(inboxNotRefreshed)).not.toBeInTheDocument();
    } finally {
      view.unmount();
    }
  }
);

// A frame containing the own reply can precede the HTTP response. The response supplies its ID,
// which the Inbox's current thread already contains, so no second frame is needed.
test("an Inbox Reply on an open ask whose frame comes before the write's answer is held no longer than its landing", async () => {
  const user = userEvent.setup();
  const post = Promise.withResolvers<Comment>();
  const { field, reads, send, view, views } = await replyOnOpenAsk(user, post.promise);
  try {
    await views.inbox.send([repliedTo]);
    expect(reads()).toEqual([2, 1]);
    expect(heldNotDisabled(send, "Replying…")).toBe(true);
    expect(field.readOnly).toBe(true);

    await act(async () => post.resolve(replyOnOpen));
    await waitFor(() => expect(field.readOnly).toBe(false));
    expect(view.queryByText(inboxNotRefreshed)).not.toBeInTheDocument();
    expect(reads()).toEqual([2, 2]);
    expect(send).toHaveFocus();
  } finally {
    view.unmount();
  }
});

// The Inbox's view lists other asks but no row of an answered ask, so a Reply on that ask has no
// row to wait on: its ask is already absent. Once the Inbox's threads read has answered, nothing
// holds the Reply, and no frame comes.
test("an answered ask's Reply in an Inbox waits on no frame of the Inbox's view", async () => {
  const user = userEvent.setup();
  serveListViews().inbox.serve([openAsk]);
  const { reads, threadRead, view } = renderInboxReply(async () => ownReply);
  try {
    await waitFor(() => expect(reads()).toEqual([1, 1]));
    threadRead.resolve(emptyReplies);
    const field = view.getByRole("textbox", { name: "Reply" }) as HTMLTextAreaElement;
    await user.click(field);
    await user.paste("Shipping it today.");
    await user.click(view.getByRole("button", { name: "Reply" }));
    await waitFor(() => expect(reads()).toEqual([1, 2]));
    await waitFor(() => expect(field.readOnly).toBe(false));
    expect(view.queryByText(inboxNotRefreshed)).not.toBeInTheDocument();
    expect(reads()).toEqual([1, 2]);
  } finally {
    view.unmount();
  }
});

// A process that refuses the Inbox's view fails the Inbox's read until the next socket's frame,
// so no frame can show the ask's row removed or closed before then: an Answer that lands then is
// held no longer than its write, though the route's rows have not come yet.
test("an Inbox Answer is held no longer than its write once a process refuses the Inbox's view", async () => {
  const user = userEvent.setup();
  const out = Promise.withResolvers<Ask>();
  const route = Promise.withResolvers<InboxRow[]>();
  const getInbox = spyOn(api, "getInbox").mockReturnValue(route.promise);
  const { queryClient, send, view, views } = await answerWithEnter(() => out.promise, user, true);
  try {
    await waitFor(() => expect(heldNotDisabled(send, "Answer")).toBe(true));
    const socket = views.sockets.latest();
    await act(async () => {
      socket.receive(errorFrame(socket.subscribed("inbox").sub, "INVALID_FRAME", "unknown view"));
    });
    await waitFor(() => expect(getInbox).toHaveBeenCalledTimes(1));
    expect(queryClient.getQueryState(inboxQuery().queryKey)?.status).toBe("error");
    expect(heldNotDisabled(send, "Answer")).toBe(true);

    await act(async () => out.resolve(null as unknown as Ask));
    await waitFor(() => expect(heldNotDisabled(send, "Answer")).toBe(false));
    expect(view.queryByText(inboxNotRefreshed)).not.toBeInTheDocument();
    expect(send.textContent).toBe("Answer");
    expect(views.inbox.frames()).toBe(1);
  } finally {
    view.unmount();
    route.resolve([]);
    getInbox.mockRestore();
  }
});

// A composer of the same ask outside the Inbox - the page under the Inbox drawer - sends under the
// ask's own name (`useSending`), which the Inbox's writes do not hold. While its reply is out the
// Inbox's Reply says so and is held, so it never looks free while a press of it sends nothing.
test("an Inbox Reply is held, saying Replying, while a composer outside the Inbox sends a reply to the same ask", async () => {
  const user = userEvent.setup();
  const outsidePost = Promise.withResolvers<Comment>();
  const sent: string[] = [];
  const outside = (
    <div data-testid="page-thread">
      <AskThread
        ask={settledAsk}
        order="oldest"
        thread={{ data: thread(settledAsk) } as unknown as AskThreadQuery}
      />
    </div>
  );
  // Both composers post the same request, so its answer tells them apart by order: the page's
  // Reply is pressed first, and any post after it is the Inbox's.
  const { view } = renderInboxReply(
    async () => {
      if (sent.length === 0) {
        sent.push("page");
        return outsidePost.promise;
      }
      sent.push("inbox");
      return ownReply;
    },
    undefined,
    outside
  );
  try {
    const page = within(await view.findByTestId("page-thread"));
    const pane = within(view.getByTestId("inbox-pane"));
    await user.click(page.getByRole("textbox", { name: "Reply" }));
    await user.paste("Shipping it today.");
    await user.click(page.getByRole("button", { name: "Reply" }));
    await waitFor(() => expect(sent).toEqual(["page"]));

    const inboxField = pane.getByRole("textbox", { name: "Reply" }) as HTMLTextAreaElement;
    const inboxSend = await pane.findByRole<HTMLButtonElement>("button", { name: "Replying…" });
    expect(heldNotDisabled(inboxSend, "Replying…")).toBe(true);
    expect(inboxField).toHaveValue("Shipping it today.");
    expect(inboxField.readOnly).toBe(true);
    await user.click(inboxSend);
    expect(sent).toEqual(["page"]);

    // The landing clears the ask's draft, which both boxes show, and lets the Inbox's go.
    await act(async () => outsidePost.resolve(ownReply));
    await waitFor(() => expect(inboxField.readOnly).toBe(false));
    expect(inboxSend.textContent).toBe("Reply");
    expect(sent).toEqual(["page"]);
  } finally {
    view.unmount();
  }
});
