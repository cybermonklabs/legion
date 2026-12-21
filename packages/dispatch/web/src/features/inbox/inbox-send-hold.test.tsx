/**
 * The reader's own Answer and Reply in an Inbox, on the Inbox's own writes: each card is drawn
 * under the writes `Inbox` provides (`InboxAskWrites`, `useOutstandingAnswerWrites`) and under its
 * own Send's hold on the row the reader is on (`useInboxOwnSend`), and its Answer or Reply reads
 * them (`useInboxSendHold`). An Inbox Send holds its form from the press through the read of the
 * Inbox after it, and that read's bound ends the hold with its reason; the busy word shows only
 * while the write is out, on a form drawn again meanwhile too, and no commit after the landing
 * draws it.
 */
import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { onlineManager, useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { act, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useEffect, useRef, useState } from "react";

import { disarm } from "../../__tests__/armed-press";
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
import { answerAskAnswers, answerIssueComments } from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, REQUEST_DEADLINE_MS, requestTimeoutMessage } from "../../api/client";
import {
  dismissedThreadsQuery,
  inboxQuery,
  inboxThreadsQuery,
  myRepliesCountQuery,
} from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type {
  AgentStateRow,
  AnswerAskInput,
  Ask,
  Comment,
  CreateCommentInput,
  InboxRow,
  MyRepliesResponse,
} from "../../api/types";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import { MentionComposer } from "../conversation/MentionComposer";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { replyRow } from "../threads/replies-fixture";
import { AskCard } from "./AskCard";
import { AskThread, type AskThreadQuery } from "./AskThread";
import { answerDraftsSignedIn } from "./answer-drafts";
import { answeredAsk, installAskCardApiMocks, renderCard, thread } from "./ask-card-fixture";
import { issueAsk } from "./inbox-fixture";
import { type InboxListRow, rowId } from "./list-row";
import {
  AskAnswerWritesContext,
  AskClarificationWritesContext,
  AskDeclineWritesContext,
  AskReplyWritesContext,
  useOutstandingAnswerWrites,
} from "./outstanding-answers";
import { InboxOwnSendContext, useInboxOwnSend } from "./own-send-landing";
import type { PlacedRow } from "./selection-place";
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

function InboxAnswerRead({ read }: { read: () => Promise<InboxRow[]> }) {
  useQuery({ ...inboxQuery(), queryFn: read });
  return null;
}

/** Draws `open`'s card in the Inbox's reading column, on the row the reader is on, picks or types
 *  an answer, and presses Answer with Enter. `answerAsk` is what Dispatch answers the answer's
 *  request with (`answerAskAnswers`). */
async function answerWithEnter(
  answerAsk: (id: string, input: AnswerAskInput) => Promise<Ask>,
  user: UserEvent,
  read?: () => Promise<InboxRow[]>,
  Recorded?: Commits<null>["Recorded"],
  open = answeredAsk({ answer: null, state: "open" })
) {
  answerAskAnswers().mockImplementation((id, input) => answerAsk(id, input));
  const card = (
    <AskCard ask={open} getAskThread={async () => thread(open)} initialThread={thread(open)} />
  );
  const content = Recorded === undefined ? card : <Recorded host={null}>{card}</Recorded>;
  const subject: InboxListRow = { ask: issueAsk({ id: open.id }), kind: "ask" };
  const inbox = (showCard: boolean) => (
    <InboxWrites subject={subject}>
      <div data-testid="inbox-pane">
        {read === undefined ? null : <InboxAnswerRead read={read} />}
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
  const { view } = rendered;
  try {
    if ((open.options ?? []).length === 0) {
      await user.click(await view.findByLabelText("Your answer"));
      await user.paste("Ship it.");
    } else {
      await user.click(await view.findByRole("radio", { name: "Ship" }));
    }
    const send = view.getByRole("button", { name: "Answer" }) as HTMLButtonElement;
    act(() => send.focus());
    await user.keyboard("{Enter}");
    return {
      ...rendered,
      send,
      setAnswerVisible: (visible: boolean) => rendered.rerender(inbox(visible)),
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
  const nextRead = Promise.withResolvers<InboxRow[]>();
  const sent: AnswerAskInput[] = [];
  let reads = 0;
  const { send, view } = await answerWithEnter(
    (_id, input) => {
      sent.push(input);
      return out.promise;
    },
    user,
    () => (reads++ === 0 ? Promise.resolve([]) : nextRead.promise)
  );
  try {
    await waitFor(() => expect(heldNotDisabled(send, "Answer")).toBe(true));
    expect(reads).toBe(1);
    // A recorded answer without a response body leaves the form available to inspect.
    await act(async () => out.resolve(null as unknown as Ask));
    await waitFor(() => expect(reads).toBe(2));
    await waitFor(() => expect(send.textContent).toBe("Answer"));
    expect(heldNotDisabled(send, "Answer")).toBe(true);
    expect(send).toHaveFocus();
    await user.keyboard("{Enter}");
    await user.click(send);
    expect(sent).toHaveLength(1);

    await act(async () => nextRead.resolve([]));
    await waitFor(() => expect(heldNotDisabled(send, "Answer")).toBe(false));
    expect(reads).toBe(2);
    expect(sent).toHaveLength(1);
  } finally {
    view.unmount();
  }
});

// An answer that landed is no unsent draft. The card the Inbox keeps drawn while its read after
// the answer is out, and until that read drops the row, still reads Answer, from the pick beside
// the cleared words; when the card leaves the pick goes too, and the tab keeps no draft of the
// answered ask.
test("an answered ask's pick goes when its card leaves after the Inbox's read, and the card reads Answer until then", async () => {
  answerDraftsSignedIn("alice");
  const user = userEvent.setup();
  const out = Promise.withResolvers<Ask>();
  const nextRead = Promise.withResolvers<InboxRow[]>();
  let reads = 0;
  const kept = () => window.sessionStorage.getItem("dispatch.draft:answer:ask-1");
  const { send, setAnswerVisible, view } = await answerWithEnter(
    () => out.promise,
    user,
    () => (reads++ === 0 ? Promise.resolve([]) : nextRead.promise)
  );
  try {
    await act(async () => out.resolve(null as unknown as Ask));
    await waitFor(() => expect(reads).toBe(2));
    expect(send.textContent).toBe("Answer");
    expect(heldNotDisabled(send, "Answer")).toBe(true);
    expect(kept()).not.toBeNull();

    await act(async () => nextRead.resolve([]));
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
  const nextRead = Promise.withResolvers<InboxRow[]>();
  let reads = 0;
  const { send, setAnswerVisible, view } = await answerWithEnter(
    () => out.promise,
    user,
    () => (reads++ === 0 ? Promise.resolve([]) : nextRead.promise)
  );
  try {
    await act(async () => out.resolve(null as unknown as Ask));
    await waitFor(() => expect(reads).toBe(2));
    await act(async () => nextRead.resolve([]));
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

// The reader moves to another row once the answer has landed and comes back before the Inbox's
// read after it is adopted: the card is drawn anew, and the Inbox's own hold on the ask, which
// outlives the card, keeps its action at Answer, never an offer to ask back on an answered ask.
test("an Inbox Answer drawn again after its write landed and before the Inbox's read is adopted still reads Answer", async () => {
  const user = userEvent.setup();
  const out = Promise.withResolvers<Ask>();
  const nextRead = Promise.withResolvers<InboxRow[]>();
  let reads = 0;
  const { send, setAnswerVisible, view } = await answerWithEnter(
    () => out.promise,
    user,
    () => (reads++ === 0 ? Promise.resolve([]) : nextRead.promise)
  );
  try {
    await act(async () => out.resolve(null as unknown as Ask));
    await waitFor(() => expect(reads).toBe(2));
    expect(send.textContent).toBe("Answer");
    act(() => setAnswerVisible(false));
    act(() => setAnswerVisible(true));
    const again = view.getByRole("button", { name: "Answer" });
    expect(again).not.toBe(send);
    expect(view.queryByRole("button", { name: "Ask back" })).toBeNull();
    await act(async () => nextRead.resolve([]));
  } finally {
    view.unmount();
  }
});

/** The list the reader moves over while an answer of the question is out: another row, and the
 *  question's row while `listed`, each a control whose press selects it, over the reading pane,
 *  which draws the question's card while its row is selected. */
function QuestionList({ listed, open }: { listed: boolean; open: Ask }): ReactNode {
  const [selected, setSelected] = useState(true);
  return (
    <main>
      <button {...heldPress(false, () => setSelected(false))} type="button">
        Other row
      </button>
      {listed ? (
        <button {...heldPress(false, () => setSelected(true))} type="button">
          Question row
        </button>
      ) : null}
      <div data-testid="inbox-pane">
        {listed && selected ? (
          <AskCard
            ask={open}
            getAskThread={async () => thread(open)}
            initialThread={thread(open)}
          />
        ) : null}
      </div>
    </main>
  );
}

// The reader answers, then moves to another row and back while the answer is out: the press of
// the question's row draws its card again, and that press began no write. The form drawn again
// holds no press of it, so once the answer has landed and the Inbox's read after it takes the row
// away, past the frame and the task the row's press lives, the focus falls to the body, as it does
// for an update.
test("an Inbox answer form drawn again while its answer is out holds no press, and the read that takes its row leaves the focus on the body", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const out = Promise.withResolvers<Ask>();
  const nextRead = Promise.withResolvers<InboxRow[]>();
  let reads = 0;
  const read = () => (reads++ === 0 ? Promise.resolve([]) : nextRead.promise);
  const answerAsk = answerAskAnswers().mockImplementation(() => out.promise);
  const open = answeredAsk({ answer: null, state: "open" });
  const subject: InboxListRow = { ask: issueAsk({ id: open.id }), kind: "ask" };
  const inbox = (listed: boolean) => (
    <InboxWrites subject={subject}>
      <InboxAnswerRead read={read} />
      <QuestionList listed={listed} open={open} />
    </InboxWrites>
  );
  const { rerender, view } = renderCard(
    inbox(true),
    new DispatchQueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    })
  );
  const press = async (control: HTMLElement) => {
    act(() => control.focus());
    await user.keyboard("{Enter}");
  };
  try {
    await user.click(await view.findByRole("radio", { name: "Ship" }));
    await press(view.getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    await press(view.getByRole("button", { name: "Other row" }));
    expect(within(view.getByTestId("inbox-pane")).queryByRole("radio")).toBeNull();
    await afterFrameAndTasks();

    const row = view.getByRole("button", { name: "Question row" });
    await press(row);
    const pane = within(view.getByTestId("inbox-pane"));
    const answering = await pane.findByRole<HTMLButtonElement>("button", { name: "Answering…" });
    expect(heldNotDisabled(answering, "Answering…")).toBe(true);
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(row);

    await act(async () => out.resolve(null as unknown as Ask));
    await waitFor(() => expect(reads).toBe(2));
    act(() => rerender(inbox(false)));
    await act(async () => nextRead.resolve([]));
    await afterFrameAndTasks();
    expect(row).not.toBeInTheDocument();
    expect(document.activeElement, "the form drawn again held the row's press").toBe(document.body);
  } finally {
    out.resolve(null as unknown as Ask);
    nextRead.resolve([]);
    disarm();
    view.unmount();
    stopFocusFixup();
  }
});

test("the answer's read hold, after the write lands, ends at the write deadline", async () => {
  jest.useFakeTimers();
  const out = Promise.withResolvers<Ask>();
  const read = Promise.withResolvers<InboxRow[]>();
  let reads = 0;
  const { send, view } = await answerWithEnter(
    () => out.promise,
    userOnFakeClock(),
    () => (reads++ === 0 ? Promise.resolve([]) : read.promise)
  );
  try {
    await tick(20);
    expect(heldNotDisabled(send, "Answer")).toBe(true);
    await jump(5_000);
    await act(async () => out.resolve(null as unknown as Ask));
    await tick(20);
    expect(reads).toBe(2);
    expect(heldNotDisabled(send, "Answer")).toBe(true);
    await jump(REQUEST_DEADLINE_MS - 1_000);
    expect(heldNotDisabled(send, "Answer")).toBe(true);
    expect(view.queryByText(inboxNotRefreshed)).not.toBeInTheDocument();
    await jump(1_000);
    expect(heldNotDisabled(send, "Answer")).toBe(false);
    expect(send).toHaveFocus();
    expect(view.getByText(inboxNotRefreshed)).toBeVisible();
    await act(async () => read.resolve([]));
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
    const read = Promise.withResolvers<InboxRow[]>();
    // A bodiless success leaves the form mounted to show its label during the read.
    const written = null as unknown as Ask;
    const user = userOnFakeClock();
    const open = answeredAsk({ answer: null, options: [], state: "open" });
    const sent: [string, AnswerAskInput][] = [];
    let reads = 0;
    let button: HTMLButtonElement | undefined;
    let notifications: HeldNotifications | undefined;
    const commits = recordCommits<null>(() =>
      button?.isConnected ? (button.textContent ?? "") : ""
    );
    const {
      send: originalSend,
      setAnswerVisible,
      view,
    } = await answerWithEnter(
      (id, input) => {
        sent.push([id, input]);
        return post.promise;
      },
      user,
      () => (reads++ === 0 ? Promise.resolve([]) : read.promise),
      commits.Recorded,
      open
    );
    try {
      await tick(20);
      expect(sent).toEqual([
        [open.id, { expected_edited_at: null, selected: [], text: "Ship it." }],
      ]);
      expect(view.getByRole("button", { name: "Answering…" })).toBe(originalSend);
      expect(reads).toBe(1);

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
      expect(reads).toBe(2);
      expect(view.getByRole("button", { name: "Answer" })).toBe(send);
      expect(heldNotDisabled(send, "Answer")).toBe(true);
      expect(field.readOnly).toBe(true);

      await act(async () => read.resolve([]));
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
      await act(async () => {
        post.resolve(written);
        read.resolve([]);
      });
    }
  }));

test.each(["read completes", "read deadline expires"] as const)(
  "Inbox Answer keeps its normal label after success (%s)",
  (mode) =>
    onFakeClock(async () => {
      const post = Promise.withResolvers<Ask>();
      const read = Promise.withResolvers<InboxRow[]>();
      // A bodiless success leaves the button mounted while the Inbox reads again.
      const written = null as unknown as Ask;
      let reads = 0;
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
        const { send, view } = await answerWithEnter(
          () => post.promise,
          userOnFakeClock(),
          () => (reads++ === 0 ? Promise.resolve([]) : read.promise),
          commits.Recorded
        );
        button = send;
        unmount = view.unmount;
        await tick(20);
        expect(view.getByRole("button", { name: "Answering…" })).toBe(send);
        expect(reads).toBe(1);

        await act(async () => post.resolve(written));
        await tick(20);
        expect(reads).toBe(2);
        expect(view.getByRole("button", { name: "Answer" })).toBe(send);
        expect(heldNotDisabled(send, "Answer")).toBe(true);

        const sinceLanded = commits.markAt(send, "end-read-hold");
        send.dispatchEvent(new Event("end-read-hold"));
        notifications = holdNotifications();
        if (mode === "read completes") {
          await act(async () => read.resolve([]));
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
        await act(async () => {
          post.resolve(written);
          read.resolve([]);
        });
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

/** Draws the settled ask's thread in the Inbox's reading column, on the row of the ask's thread,
 *  with the Inbox's reads a Send reads again (`readInboxAfterSend`): its asks, its threads, and
 *  the replies reads beside them. The first read of each answers at once; the asks' second read
 *  waits on `askRead` and every later one on `followUp`, and the threads' second waits on
 *  `threadRead`. `outside`, where given, is drawn beside the Inbox, under none of its writes.
 *  `createReply` answers every reply to the ask that a composer posts, the Inbox's and the one
 *  `outside` draws alike. */
function renderInboxReply(
  createReply: ReplyAnswer,
  Recorded?: Commits<null>["Recorded"],
  outside?: ReactNode
) {
  answerIssueComments().mockImplementation((issueKey, input) => createReply(issueKey, input));
  const askRead = Promise.withResolvers<InboxRow[]>();
  const followUp = Promise.withResolvers<InboxRow[]>();
  const threadRead = Promise.withResolvers<MyRepliesResponse>();
  let askReads = 0;
  let threadReads = 0;
  let dismissedReads = 0;
  let countReads = 0;
  const replied: string[] = [];
  function InboxReads() {
    useQuery({
      ...inboxQuery(),
      queryFn: () => {
        askReads += 1;
        if (askReads === 1) return Promise.resolve([]);
        return askReads === 2 ? askRead.promise : followUp.promise;
      },
    });
    useQuery({
      ...inboxThreadsQuery(),
      queryFn: () => (threadReads++ === 0 ? Promise.resolve(emptyReplies) : threadRead.promise),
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
  const askThread = { data: thread(settledAsk) } as unknown as AskThreadQuery;
  const composer = <AskThread ask={settledAsk} order="oldest" thread={askThread} />;
  const content = Recorded === undefined ? composer : <Recorded host={null}>{composer}</Recorded>;
  const subject: InboxListRow = {
    kind: "thread",
    thread: replyRow(settledAsk.id, { kind: "ask" }),
  };
  const inbox = (showReply: boolean) => (
    <>
      {outside}
      <InboxWrites onLanded={(askId) => replied.push(askId)} subject={subject}>
        <div data-testid="inbox-pane">
          <InboxReads />
          {showReply ? content : null}
        </div>
      </InboxWrites>
    </>
  );
  const { rerender, view } = renderCard(inbox(true), queryClient);
  return {
    askRead,
    followUp,
    queryClient,
    reads: () => [askReads, threadReads],
    relatedReads: () => [dismissedReads, countReads],
    replied,
    threadRead,
    setReplyVisible: (visible: boolean) => rerender(inbox(visible)),
    view,
  };
}

test.each([false, true])(
  "an answered ask's Reply in an Inbox stays held until the Inbox is read again (recovered: %s)",
  async (recovered) => {
    const user = userEvent.setup();
    const sent: CreateCommentInput[] = [];
    const { askRead, reads, relatedReads, replied, threadRead, view } = renderInboxReply(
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
      await waitFor(() => expect(reads()).toEqual([2, 2]));
      await waitFor(() => expect(send.textContent).toBe("Reply"));
      expect(sent).toEqual([{ ask_id: settledAsk.id, body: "Shipping it today." }]);
      expect(replied).toEqual([settledAsk.id]);
      expect(heldNotDisabled(send, "Reply")).toBe(true);
      expect(send).toHaveFocus();
      expect(field.readOnly).toBe(true);
      await act(async () => askRead.resolve([]));
      await user.type(field, "More");
      expect(field).toHaveValue("");
      expect(field.readOnly).toBe(true);

      await act(async () => threadRead.resolve(emptyReplies));
      await waitFor(() => expect(field.readOnly).toBe(false));
      await user.type(field, "More");
      expect(field).toHaveValue("More");
      expect(heldNotDisabled(send, "Reply")).toBe(false);
      expect(sent).toHaveLength(1);
      expect(reads()).toEqual([2, 2]);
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
  const { askRead, reads, threadRead, view } = renderInboxReply(() => landing.promise);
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
    expect(reads()).toEqual([2, 2]);
    expect(field.readOnly).toBe(true);
    expect(send).toHaveFocus();

    await jump(REQUEST_DEADLINE_MS - 1_000);
    expect(field.readOnly).toBe(true);
    expect(view.queryByText(inboxNotRefreshed)).not.toBeInTheDocument();
    await jump(1_000);
    expect(field.readOnly).toBe(false);
    expect(view.getByText(inboxNotRefreshed)).toBeVisible();
    await act(async () => askRead.resolve([]));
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
    const { askRead, reads, setReplyVisible, threadRead, view } = renderInboxReply(
      (_issue, input) => {
        sent.push(input);
        return post.promise;
      },
      commits.Recorded
    );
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
      expect(reads()).toEqual([2, 2]);
      expect(view.getByRole("button", { name: "Reply" })).toBe(send);
      expect(heldNotDisabled(send, "Reply")).toBe(true);
      expect(field.readOnly).toBe(true);

      await act(async () => {
        askRead.resolve([]);
        threadRead.resolve(emptyReplies);
      });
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
        askRead.resolve([]);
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
      const { askRead, reads, threadRead, view } = renderInboxReply(
        () => post.promise,
        commits.Recorded
      );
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
        expect(reads()).toEqual([2, 2]);
        expect(view.getByRole("button", { name: "Reply" })).toBe(send);
        expect(field.readOnly).toBe(true);

        const sinceLanded = commits.markAt(send, "end-read-hold");
        send.dispatchEvent(new Event("end-read-hold"));
        notifications = holdNotifications();
        if (mode === "read completes") {
          await act(async () => {
            askRead.resolve([]);
            threadRead.resolve(emptyReplies);
          });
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
          askRead.resolve([]);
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
      const statesAnswer = Promise.withResolvers<AgentStateRow[]>();
      const states = spyOn(api, "listAgentStates").mockReturnValue(statesAnswer.promise);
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
        }
        await user.click(field);
        await user.paste("[@Planner](dispatch://agent/preparing-planner) please look.");
        const body = field.value;
        // Send retries the refused reply with the edited draft, through the same send handler as
        // Retry. The held clock leaves its new recipient unknown until this press asks for states.
        await user.click(send);
        const press = pressOfWrite();
        expect(press).not.toBeNull();
        if (retry) expect(press).not.toBe(refusedPress);
        expect(states).toHaveBeenCalledWith(["preparing-planner"], []);
        expect(createComment).toHaveBeenCalledTimes(retry ? 1 : 0);
        expect(field.readOnly).toBe(true);
        expect(heldNotDisabled(send, "Send")).toBe(true);
        expect(send).toHaveFocus();
        await act(nextFrame);
        await tick(200);
        expect(pressOfWrite()).toBe(press);

        await act(async () =>
          statesAnswer.resolve([
            {
              capabilities: ["aside"],
              dir: "/workspaces/planner",
              host: "host-a",
              last_seen: null,
              machine_id: "host-a",
              roles: [],
              session_id: "preparing-planner",
              state: "live",
              title: "Planner",
            },
          ])
        );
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
          statesAnswer.resolve([]);
          post.resolve(ownReply);
        });
        states.mockRestore();
        createComment.mockRestore();
      }
    })
);

test("the Inbox Reply waits for an offline read and its queued follow-up", async () => {
  const user = userEvent.setup();
  const wasOnline = onlineManager.isOnline();
  const { askRead, followUp, queryClient, reads, replied, threadRead, view } = renderInboxReply(
    async () => ownReply
  );
  const queryKey = inboxQuery().queryKey;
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
    await waitFor(() => expect(reads()).toEqual([2, 2]));
    await act(async () => {
      askRead.resolve([]);
      threadRead.resolve(emptyReplies);
    });
    await waitFor(() => expect(reads()).toEqual([3, 2]));
    expect(heldNotDisabled(send, "Reply")).toBe(true);
    expect(send).toHaveFocus();
    await act(async () => followUp.resolve([]));
    await waitFor(() => expect(field.readOnly).toBe(false));
    expect(reads()).toEqual([3, 2]);
  } finally {
    view.unmount();
    onlineManager.setOnline(wasOnline);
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
