import { afterEach, beforeAll, describe, expect, jest, spyOn, test } from "bun:test";
import type {
  AskRead,
  CommentThreadPage,
  CommentThreadRow,
  MessageRead,
  MessageThreadPage,
  MyRepliesResponse,
  MyReplyRow,
} from "@legion/contracts";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import {
  BODY,
  newQueryClient,
  REFUSAL,
  signedInAsReader,
} from "../../../__tests__/draft-matrix-fixture";
import { jump, realClock } from "../../../__tests__/fake-clock";
import { pressAsInputMethod } from "../../../__tests__/input-method-keys";
import {
  dwellOn,
  type IntersectionControl,
  installIntersectionObserver,
} from "../../../__tests__/intersection-observer";
import { keyedAttempt } from "../../../__tests__/keyed-attempt";
import { pictureRun } from "../../../__tests__/picture-runs";
import { plannerAgent } from "../../../__tests__/search-fixture";
import { answerInboxDismisses, answerThreadReads } from "../../../__tests__/send-answers";
import { ApiError, api } from "../../../api/client";
import { myRepliesOwnerQuery } from "../../../api/queries";
import type { Message } from "../../../api/types";
import { compareTimestamps } from "../../../lib/timestamps";
import { calloutSuccessBg, pageHairBorder, pagePaneBg, pagePaperBg } from "../../../theme/classes";
import {
  borderDefault,
  inputClasses,
  pageInkText,
  pageLineBorder,
  pageMutedText,
} from "../../../theme/shell-classes";
import { ASK_DECLINE_WORDS, ASK_FORM_WORDS } from "../../ask-body/ask-body-words";
import { dashboardRepliesQuery } from "../../dashboard/useWaitingItems";
import * as readersPlace from "../../doc/readers-place";
import { agentsQuery } from "../../refs/agent-registry";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { NoTooltips } from "../NoTooltips";
import {
  ANSWER_LINES,
  CONTROL_LABELS,
  DECLARED_WORDS,
  THREADS_WORDS,
  wordsIn,
} from "../page-words";
import { publishedNames } from "../projection-fixture";
import { AppProviders } from "../slots/stage-fixtures";
import agentsBody from "./fixtures/agents-registry.json";
import approvalBody from "./fixtures/asks-approval.json";
import decisionsBody from "./fixtures/asks-decision-block.json";
import asksThreadBody from "./fixtures/asks-thread.json";
import commentsInBody from "./fixtures/comments-in.json";
import commentsInBeforeBody from "./fixtures/comments-in-before.json";
import changedBody from "./fixtures/comments-orphaned-changed.json";
import deletedBody from "./fixtures/comments-orphaned-deleted.json";
import resolvedBody from "./fixtures/comments-resolved.json";
import messageCreatedBody from "./fixtures/message-created.json";
import messagesInBody from "./fixtures/messages-in.json";
import messagesNoneBody from "./fixtures/messages-none.json";
import noteBody from "./fixtures/messages-note.json";
import repliesBody from "./fixtures/replies-limit-200.json";
import { recordPageQuery } from "./record-reads";
import { drawOpenedRecord } from "./record-test-fixture";
import { ThreadRow } from "./ThreadRow";
import { capturedRecord } from "./thread-fixtures";
import { routePagesQuery } from "./thread-reads";
import {
  answerThreads,
  drawThreads,
  ISSUE,
  KEY,
  stubWindow,
  threadsAt,
} from "./threads-view-fixture";

/**
 * The opened record of Threads (dispatch://INFRA-5704/spec#b-r-open, R9) over the server's answers
 * captured at the stack base (`fixtures/README.md`): the read mark, the boxes and the send (R11),
 * the renderer its entries are drawn through, and the link of a record on text to its node (R8).
 */

const COMMENTS = (commentsInBody as unknown as CommentThreadPage).threads ?? [];
const MESSAGES = (messagesInBody as unknown as MessageThreadPage).threads ?? [];

/** The thread of a page whose root's words begin with `words`. */
function commentThread(words: string) {
  const found = COMMENTS.find((row) => row.comment.body.startsWith(words));
  if (found === undefined) throw new Error(`No comment page of the fixtures holds "${words}".`);
  return found;
}

/** The reader's remark, with the planner's reply and the Legion daemon's: a thread of the
 *  reader's unread set (`replies-limit-200.json`). */
const REMARK = commentThread("The list should name the daemon");
/** The reader's comment on the spec's text, also of the unread set. */
const TEXT = commentThread("Is a tie broken by the id?");
/** The settled question with replies, of no row of the unread set. */
const SETTLED = asksThreadBody.threads.find((row) => row.question.startsWith("Does the list keep"));
/** The question still open, with replies, which the reader may answer or decline. */
const OPEN_ASK = asksThreadBody.threads.find((row) =>
  row.question.startsWith("Should Waiting on me")
);
/** The reader's message to the planner's role, with the planner's replies. */
const FIRST_MESSAGE = MESSAGES.find((row) => row.message.body.startsWith("Can the list show"));

/** The key All's comment pages stand under with no narrowing (`routePagesQuery`), where a case
 *  writes a new reply into the reader's remark. */
const ALL_COMMENT_PAGES = routePagesQuery(
  KEY,
  { route: "comments" },
  { narrowing: {}, person: "in" }
).queryKey;

/** The newest time of a thread's root and its replies, which its read mark reads through. */
function newestOf(thread: (typeof COMMENTS)[number]): string {
  return [thread.comment, ...(thread.replies ?? [])]
    .map((post) => post.created_at)
    .reduce((newest, at) => (compareTimestamps(at, newest) > 0 ? at : newest));
}

const opened = () => document.querySelector("[data-thread-record]");
const entry = (id: string) =>
  document.querySelector<HTMLElement>(`[data-thread-entry="${id}"]`) ?? undefined;
/** The ask card a question's record is drawn as (`inbox/AskCard.tsx`, the design's 9.1), once
 *  the page's read of the issue's asks with their threads has answered. */
const askCard = (id: string) =>
  document.querySelector<HTMLElement>(`[data-ask-card="${id}"]`) ?? undefined;
const box = (which: string) =>
  document.querySelector<HTMLElement>(`[data-thread-box="${which}"]`) ?? undefined;
const replyField = (which: string) =>
  within(box(which) ?? document.body).getByRole<HTMLTextAreaElement>("textbox", {
    name: CONTROL_LABELS.reply,
  });

/** The read mark's watched element of the opened record, once the mark watches it. */
async function watchedFoot(control: IntersectionControl): Promise<Element> {
  return waitFor(() => {
    const foot = opened()?.querySelector("[data-thread-read]");
    expect(foot, "the opened record draws no read mark's foot").toBeTruthy();
    expect(control.observed()).toContain(foot as Element);
    return foot as Element;
  });
}

/** Restores the real clock a case installed the fake one for, where it still stands: a case that
 *  failed before it installed it leaves the real one. */
function restoreClock(): void {
  try {
    realClock();
  } catch {
    jest.useRealTimers();
  }
}

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(() => {
  jest.useRealTimers();
});

describe("the read mark (R9)", () => {
  test("a record whose newest entry stood on screen under a second sends no mark, and once it stood a second one, with the thread's id and the newest entry's time", async () => {
    const window = stubWindow(1440);
    const control = installIntersectionObserver();
    const mark = answerThreadReads().mockResolvedValue(undefined);
    answerThreads();
    const drawn = drawThreads(threadsAt(REMARK.comment.id));
    try {
      const foot = await watchedFoot(control);
      jest.useFakeTimers();
      await dwellOn(control, foot, { height: 100, visible: 74 });
      expect(mark, "less than three quarters starts no dwell").not.toHaveBeenCalled();
      act(() => control.show(foot));
      act(() => {
        jest.advanceTimersByTime(999);
      });
      expect(mark).not.toHaveBeenCalled();
      await jump(1);
      expect(mark.mock.calls).toEqual([
        [REMARK.comment.id, { read_through: newestOf(REMARK) }, keyedAttempt],
      ]);
    } finally {
      restoreClock();
      drawn.done();
      mark.mockRestore();
      control.restore();
      window.restore();
    }
  });

  test("a row drawn and not opened sends no mark", async () => {
    const window = stubWindow(1440);
    const control = installIntersectionObserver();
    const mark = answerThreadReads().mockResolvedValue(undefined);
    const stateReads = spyOn(api, "listMyReplies");
    answerThreads();
    const drawn = drawThreads(`${threadsAt()}?choice=all`);
    try {
      await waitFor(() => expect(document.querySelectorAll("[data-thread-row]").length).toBe(20));
      jest.useFakeTimers();
      for (const element of document.querySelectorAll("[data-thread-row]")) {
        act(() => control.show(element));
      }
      await jump(2_000);
      expect(mark).not.toHaveBeenCalled();
      expect(control.observed(), "a row drawn is watched for a read mark").toEqual([]);
      expect(stateReads).toHaveBeenCalled();
      expect(
        stateReads.mock.calls.filter(
          ([params]) => params.state === "inbox" || params.state === "dismissed"
        )
      ).toEqual([]);
    } finally {
      restoreClock();
      drawn.done();
      mark.mockRestore();
      stateReads.mockRestore();
      control.restore();
      window.restore();
    }
  });

  test("a second record opened sends its own mark and reads the reader's unread threads no second time", async () => {
    const window = stubWindow(1440);
    const control = installIntersectionObserver();
    const mark = answerThreadReads().mockResolvedValue(undefined);
    const sent = answerThreads();
    const drawn = drawThreads(threadsAt(REMARK.comment.id));
    try {
      const first = await watchedFoot(control);
      expect(sent.limited, "opening a record read the unread threads other than once").toBe(1);
      jest.useFakeTimers();
      await dwellOn(control, first);
      realClock();
      // The mark that landed reads the unread threads again, as `useMarkThreadRead` asks. That
      // read is the mark's, after its PUT, and no opening's.
      await waitFor(() => expect(drawn.client.isFetching()).toBe(0));
      const read = sent.limited;
      drawn.go(threadsAt(TEXT.comment.id));
      const second = await waitFor(() => {
        expect(opened()).toHaveAttribute("data-thread-record", TEXT.comment.id);
        return watchedFoot(control);
      });
      await waitFor(() => expect(drawn.client.isFetching()).toBe(0));
      expect(sent.limited, "opening the second record read the unread threads again").toBe(read);
      jest.useFakeTimers();
      await dwellOn(control, second);
      expect(mark.mock.calls.map((call) => call.slice(0, 2))).toEqual([
        [REMARK.comment.id, { read_through: newestOf(REMARK) }],
        [TEXT.comment.id, { read_through: newestOf(TEXT) }],
      ]);
    } finally {
      restoreClock();
      drawn.done();
      mark.mockRestore();
      control.restore();
      window.restore();
    }
  });

  test("a record of a thread outside the reader's unread set sends no mark", async () => {
    const window = stubWindow(1440);
    const control = installIntersectionObserver();
    const mark = answerThreadReads().mockResolvedValue(undefined);
    const sent = answerThreads();
    const drawn = drawThreads(threadsAt(SETTLED?.id));
    try {
      await waitFor(() => expect(opened()).toHaveAttribute("data-thread-record", SETTLED?.id));
      await waitFor(() => expect(sent.limited).toBe(1));
      const foot = opened()?.querySelector("[data-reply]") ?? opened();
      expect(foot).toBeTruthy();
      expect(control.observed()).not.toContain(foot as Element);
      jest.useFakeTimers();
      await dwellOn(control, foot as Element);
      expect(mark).not.toHaveBeenCalled();
    } finally {
      restoreClock();
      drawn.done();
      mark.mockRestore();
      control.restore();
      window.restore();
    }
  });

  test("a new entry while the record is open sends a mark through its time once it dwells", async () => {
    const window = stubWindow(1440);
    const control = installIntersectionObserver();
    const mark = answerThreadReads().mockResolvedValue(undefined);
    answerThreads();
    const drawn = drawThreads(threadsAt(REMARK.comment.id));
    const later = "2026-11-26T12:00:00Z";
    try {
      const first = await watchedFoot(control);
      jest.useFakeTimers();
      await dwellOn(control, first);
      realClock();
      const reply = {
        ...(REMARK.replies?.[0] ?? REMARK.comment),
        created_at: later,
        id: "new-reply",
      };
      act(() => {
        drawn.client.setQueryData(ALL_COMMENT_PAGES, (data) =>
          data === undefined
            ? data
            : {
                ...data,
                pages: data.pages.map((page) => ({
                  ...page,
                  threads: (page.threads ?? []).map((row) =>
                    "comment" in row && row.comment.id === REMARK.comment.id
                      ? {
                          ...row,
                          last_activity_at: later,
                          replies: [...(row.replies ?? []), reply],
                        }
                      : row
                  ),
                })),
              }
        );
      });
      await waitFor(() => expect(entry("new-reply")).toBeDefined());
      const foot = await watchedFoot(control);
      expect(entry("new-reply")?.contains(foot), "the mark does not watch the new entry").toBe(
        true
      );
      jest.useFakeTimers();
      await dwellOn(control, foot);
      expect(mark.mock.calls.map((call) => call.slice(0, 2))).toEqual([
        [REMARK.comment.id, { read_through: newestOf(REMARK) }],
        [REMARK.comment.id, { read_through: later }],
      ]);
    } finally {
      restoreClock();
      drawn.done();
      mark.mockRestore();
      control.restore();
      window.restore();
    }
  });

  test("opening a record for a non-human principal sends no unread-threads read", async () => {
    const window = stubWindow(1440);
    const control = installIntersectionObserver();
    const mark = answerThreadReads().mockResolvedValue(undefined);
    const sent = answerThreads();
    const client = newQueryClient();
    client.setQueryData(["whoami"], {
      event_head: "0",
      kind: "session",
      login: "threads-planner",
    });
    const drawn = drawThreads(threadsAt(REMARK.comment.id), { client });
    try {
      await waitFor(() =>
        expect(opened()).toHaveAttribute("data-thread-record", REMARK.comment.id)
      );
      await waitFor(() => expect(drawn.client.isFetching()).toBe(0));
      expect(
        sent.limited,
        "opening a record for a non-human principal read /me/replies?limit=200"
      ).toBe(0);
    } finally {
      drawn.done();
      mark.mockRestore();
      control.restore();
      window.restore();
    }
  });
});

/** The issue the remark is on, which its comment pages are keyed by. */
const KEY_OF_REMARK = REMARK.comment.issue_key;

describe("the boxes and the send (R9, R11)", () => {
  test("a complete refreshed comment record draws its new reply instead of a stale lookup answer without another read", async () => {
    answerThreads();
    const replies = REMARK.replies ?? [];
    const previous = replies.at(-1);
    if (previous === undefined) throw new Error("The captured remark holds no reply.");
    const reply = {
      ...previous,
      author: REMARK.comment.author,
      body: "The reply from the refreshed list.",
      created_at: "2026-12-01T00:00:00Z",
      id: "reply-from-refreshed-list",
    };
    const record = capturedRecord({
      ...REMARK,
      last_activity_at: reply.created_at,
      replies: [...replies, reply],
    });
    expect(record.earlier).toBe(0);
    const lookup = { comment: REMARK.comment, replies, replies_remaining: 0 };
    const query = recordPageQuery(record, KEY);
    const client = signedInAsReader(newQueryClient());
    client.setQueryData(query.queryKey, lookup);
    const read = spyOn(api, "getComment").mockResolvedValue(lookup);
    const view = drawOpenedRecord(record, { client });
    try {
      await waitFor(() => expect(client.isFetching()).toBe(0));
      expect(
        view.queryByText(reply.body),
        "the stale lookup hid the complete refreshed record's new reply"
      ).not.toBeNull();
      expect(read).not.toHaveBeenCalled();
    } finally {
      view.unmount();
      read.mockRestore();
    }
  });

  test("BOX-4: only an entry reply draws its named chip and Cancel reply, while both boxes keep their own drafts", async () => {
    answerThreads();
    const user = userEvent.setup();
    const view = drawThreads(threadsAt(REMARK.comment.id));
    try {
      await waitFor(() => expect(box("foot")).toBeDefined());
      expect(within(box("foot") as HTMLElement).queryByText(/Replying to/)).toBeNull();
      expect(
        within(box("foot") as HTMLElement).queryByRole("button", { name: "Cancel reply" })
      ).toBeNull();
      await user.type(replyField("foot"), "The standing draft.");
      await user.click(
        within(entry(REMARK.comment.id) as HTMLElement).getByRole("button", {
          name: CONTROL_LABELS.reply,
        })
      );
      expect(within(box(REMARK.comment.id) as HTMLElement).getByText(/Replying to/)).toBeTruthy();
      await user.type(replyField(REMARK.comment.id), "The entry draft.");
      await user.click(
        within(box(REMARK.comment.id) as HTMLElement).getByRole("button", {
          name: "Cancel reply",
        })
      );
      expect(replyField("foot")).toHaveValue("The standing draft.");
      expect(within(box("foot") as HTMLElement).queryByText(/Replying to/)).toBeNull();
      await user.click(
        within(entry(REMARK.comment.id) as HTMLElement).getByRole("button", {
          name: CONTROL_LABELS.reply,
        })
      );
      expect(replyField(REMARK.comment.id)).toHaveValue("The entry draft.");
    } finally {
      view.done();
    }
  });

  test("a reply control pressed while another reply box is open closes the first, whose draft comes back with it", async () => {
    const window = stubWindow(1440);
    answerThreads();
    const user = userEvent.setup();
    const drawn = drawThreads(threadsAt(REMARK.comment.id));
    const [planner] = REMARK.replies ?? [];
    try {
      await waitFor(() => expect(entry(REMARK.comment.id)).toBeDefined());
      const replyOf = (id: string) =>
        within(entry(id) as HTMLElement).getByRole("button", { name: CONTROL_LABELS.reply });
      await user.click(replyOf(REMARK.comment.id));
      await user.click(replyField(REMARK.comment.id));
      await user.paste(BODY);
      await user.click(replyOf(planner?.id ?? ""));
      expect(box(REMARK.comment.id), "two reply boxes stand open").toBeUndefined();
      expect(replyField(planner?.id ?? "").value, "a box took another box's draft").toBe("");
      await user.click(replyOf(REMARK.comment.id));
      expect(replyField(REMARK.comment.id).value).toBe(BODY);
      expect(box(planner?.id ?? "")).toBeUndefined();
    } finally {
      drawn.done();
      window.restore();
    }
  });

  test("the reader leaves a reply box with Escape, and it goes", async () => {
    const window = stubWindow(1440);
    answerThreads();
    const user = userEvent.setup();
    const drawn = drawThreads(threadsAt(REMARK.comment.id));
    try {
      await waitFor(() => expect(entry(REMARK.comment.id)).toBeDefined());
      await user.click(
        within(entry(REMARK.comment.id) as HTMLElement).getByRole("button", {
          name: CONTROL_LABELS.reply,
        })
      );
      await user.click(replyField(REMARK.comment.id));
      await user.keyboard("{Escape}");
      expect(box(REMARK.comment.id), "the box stays once the reader left it").toBeUndefined();
      expect(box("foot"), "the box at the foot went with it").toBeDefined();
    } finally {
      drawn.done();
      window.restore();
    }
  });

  test("a message box sends to the thread's target in its delivery, holds the words while the send is out, and goes once it is sent", async () => {
    const window = stubWindow(1440);
    answerThreads();
    const user = userEvent.setup();
    const answered = Promise.withResolvers<Message>();
    const create = spyOn(api, "createMessage").mockReturnValue(answered.promise as never);
    const root = FIRST_MESSAGE?.message;
    const drawn = drawThreads(threadsAt(root?.id));
    try {
      await waitFor(() => expect(entry(root?.id ?? "")).toBeDefined());
      await user.click(
        within(entry(root?.id ?? "") as HTMLElement).getByRole("button", {
          name: CONTROL_LABELS.reply,
        })
      );
      const field = replyField(root?.id ?? "");
      expect(field, "the reply control's box takes no caret").toHaveFocus();
      await user.type(field, "Under the root.");
      await user.click(
        within(box(root?.id ?? "") as HTMLElement).getByRole("button", {
          name: CONTROL_LABELS.reply,
        })
      );
      expect(create.mock.calls.map((call) => call.slice(0, 2)) as unknown[]).toEqual([
        [
          KEY_OF_REMARK,
          {
            body: "Under the root.",
            delivery: root?.deliveries?.[0]?.delivery,
            in_reply_to: root?.id,
            target: root?.target,
          },
        ],
      ]);
      await waitFor(() => expect(replyField(root?.id ?? "")).toBeDisabled());
      expect(
        within(box(root?.id ?? "") as HTMLElement).getByText(THREADS_WORDS.box.replying)
      ).toBeTruthy();
      expect(replyField(root?.id ?? "").value).toBe("Under the root.");
      await act(async () => answered.resolve(messageCreatedBody as unknown as Message));
      await waitFor(() => expect(box(root?.id ?? ""), "the box stays once sent").toBeUndefined());
    } finally {
      answered.resolve(messageCreatedBody as unknown as Message);
      create.mockRestore();
      drawn.done();
      window.restore();
    }
  });

  test("a refused message keeps its words and offers Retry, which sends them again", async () => {
    const window = stubWindow(1440);
    answerThreads();
    const user = userEvent.setup();
    const create = spyOn(api, "createMessage").mockRejectedValue(REFUSAL);
    const root = FIRST_MESSAGE?.message;
    const drawn = drawThreads(threadsAt(root?.id));
    try {
      await waitFor(() => expect(box("foot")).toBeDefined());
      await user.type(replyField("foot"), "At the foot.");
      await user.click(
        within(box("foot") as HTMLElement).getByRole("button", { name: CONTROL_LABELS.reply })
      );
      await within(box("foot") as HTMLElement).findByText(ANSWER_LINES.threads_reply_not_sent);
      expect(replyField("foot").value, "the refusal took the reader's words").toBe("At the foot.");
      expect(
        within(box("foot") as HTMLElement).getByRole("button", { name: CONTROL_LABELS.reply })
      ).toHaveAttribute("aria-disabled", "true");
      await user.click(
        within(box("foot") as HTMLElement).getByRole("button", { name: CONTROL_LABELS.reply })
      );
      expect(create).toHaveBeenCalledTimes(1);
      await user.click(
        within(box("foot") as HTMLElement).getByRole("button", { name: CONTROL_LABELS.retry })
      );
      await waitFor(() => expect(create).toHaveBeenCalledTimes(2));
      expect(create.mock.calls[1]?.[1]).toEqual(create.mock.calls[0]?.[1]);
    } finally {
      create.mockRestore();
      drawn.done();
      window.restore();
    }
  });

  // The browser row refuses the send with Dispatch's verdict, as here (`REFUSED_WRITE` in
  // `e2e/threads-design.ts`): an outage such as a 500 is no refusal, and the write store sends it
  // again under its key until Dispatch decides it (`writes/keyed-write.ts`).
  test("on a phone a reply Dispatch refuses says so once in the box at the record's foot, with Retry, and holds Reply until Retry sends the same words (content BOX-12)", async () => {
    const window = stubWindow(390);
    answerThreads();
    const user = userEvent.setup();
    const create = spyOn(api, "createComment").mockRejectedValue(
      new ApiError(400, { code: "INVALID_INPUT", error: "refused by the row" })
    );
    const foot = () => box("foot") as HTMLElement;
    const drawn = drawThreads(threadsAt(REMARK.comment.id));
    try {
      await waitFor(() => expect(box("foot")).toBeDefined());
      await user.type(replyField("foot"), "At the foot.");
      await user.click(within(foot()).getByRole("button", { name: CONTROL_LABELS.reply }));
      await within(foot()).findByText(ANSWER_LINES.threads_reply_not_sent);
      expect(
        within(opened() as HTMLElement).getAllByText(ANSWER_LINES.threads_reply_not_sent),
        "the record says the refusal more than once"
      ).toHaveLength(1);
      expect(replyField("foot").value, "the refusal took the reader's words").toBe("At the foot.");
      const send = within(foot()).getByRole("button", { name: CONTROL_LABELS.reply });
      expect(send, "Reply is live beside the refusal").toHaveAttribute("aria-disabled", "true");
      await user.click(send);
      expect(create).toHaveBeenCalledTimes(1);
      await user.click(within(foot()).getByRole("button", { name: CONTROL_LABELS.retry }));
      await waitFor(() => expect(create).toHaveBeenCalledTimes(2));
      expect(create.mock.calls[1]?.[1]).toEqual(create.mock.calls[0]?.[1]);
    } finally {
      create.mockRestore();
      drawn.done();
      window.restore();
    }
  });

  test("a box that writes a message offers nothing on @ and keeps the words as typed", async () => {
    const window = stubWindow(1440);
    answerThreads();
    const user = userEvent.setup();
    const drawn = drawThreads(threadsAt(FIRST_MESSAGE?.message.id));
    try {
      await waitFor(() => expect(box("foot")).toBeDefined());
      await user.type(replyField("foot"), "@plan");
      expect(screen.queryByRole("listbox"), "a message box offers parties on @").toBeNull();
      expect(replyField("foot").value).toBe("@plan");
      expect(replyField("foot")).not.toHaveAttribute("aria-expanded");
    } finally {
      drawn.done();
      window.restore();
    }
  });

  // A reader typing Chinese, Japanese or Korean drops a candidate with Escape: that Escape is the
  // input method's, marked `isComposing`, or sent unmarked with keyCode 229 after the
  // composition's end, as Safari sends it (WebKit bug 165004). In the box at the record's foot it
  // leaves the caret there; a plain Escape after it takes the caret out, and the record stays
  // (R12).
  test("an input method's Escape in the box at the foot leaves the caret there, and a plain Escape takes it out", async () => {
    const window = stubWindow(1440);
    answerThreads();
    const user = userEvent.setup();
    const root = FIRST_MESSAGE?.message;
    const drawn = drawThreads(threadsAt(root?.id));
    try {
      await waitFor(() => expect(box("foot")).toBeDefined());
      const field = replyField("foot");
      await user.click(field);
      expect(
        pressAsInputMethod(field, "Escape", {
          beforePlain: () =>
            expect(field, "an input method's Escape took the caret out of the box").toHaveFocus(),
        })
      ).toEqual({ composing: true, plain: false, safari: true });
      expect(field, "a plain Escape kept the caret in the box").not.toHaveFocus();
      expect(opened(), "a plain Escape closed the record").toHaveAttribute(
        "data-thread-record",
        root?.id ?? ""
      );
    } finally {
      drawn.done();
      window.restore();
    }
  });

  test("a comment whose author login differs from the viewer's only in case carries Edit", async () => {
    const window = stubWindow(1440);
    answerThreads({
      comments: () => ({
        ...commentsInBody,
        threads: COMMENTS.map((row) =>
          row.comment.id === REMARK.comment.id
            ? {
                ...row,
                comment: {
                  ...row.comment,
                  author: { ...row.comment.author, id: row.comment.author.id.toUpperCase() },
                },
              }
            : row
        ),
      }),
    });
    const drawn = drawThreads(threadsAt(REMARK.comment.id));
    try {
      await waitFor(() => expect(entry(REMARK.comment.id)).toBeDefined());
      expect(
        within(entry(REMARK.comment.id) as HTMLElement).getByRole("button", {
          name: CONTROL_LABELS.edit,
        }),
        "a comment whose author differs only in case omitted Edit"
      ).toBeTruthy();
    } finally {
      drawn.done();
      window.restore();
    }
  });

  test("an entry's Reply and Edit draw their marks beside their words, and on a phone the mark alone with the word still its name (content REC-9)", async () => {
    const window = stubWindow(390);
    answerThreads();
    const drawn = drawThreads(threadsAt(REMARK.comment.id));
    try {
      await waitFor(() => expect(entry(REMARK.comment.id)).toBeDefined());
      for (const name of [CONTROL_LABELS.reply, CONTROL_LABELS.edit]) {
        const control = within(entry(REMARK.comment.id) as HTMLElement).getByRole("button", {
          name,
        });
        const mark = control.querySelector("svg");
        expect(mark, `${name} draws no mark`).not.toBeNull();
        expect(mark, `${name}'s mark is read out beside its name`).toHaveAttribute(
          "aria-hidden",
          "true"
        );
        const word = within(control).getByText(name);
        expect(mark?.compareDocumentPosition(word), `${name}'s mark does not lead its word`).toBe(
          4
        );
        expect(word, `${name}'s word stays on screen on a phone`).toHaveClass("max-md:sr-only");
        expect(control, `${name} on a phone is no 36 px square`).toHaveClass(
          "max-md:w-9",
          "max-md:justify-center",
          "max-md:px-0"
        );
      }
    } finally {
      drawn.done();
      window.restore();
    }
  });

  test("a clarification sent in a question's card reads the issue's ask pages again", async () => {
    const window = stubWindow(1440);
    const sent = answerThreads();
    const user = userEvent.setup();
    const create = spyOn(api, "createComment").mockResolvedValue({
      ...(OPEN_ASK?.thread.replies[0] ?? {}),
      body: "The ones its session begins.",
      id: "ask-clarification",
    } as never);
    const drawn = drawThreads(threadsAt(OPEN_ASK?.id));
    try {
      // The record is the card, so the reader writes in the card's own box and sends with its
      // Ask back: a clarification reads the ask's owner's lists again
      // (`inbox/owner-reads.ts`), the Threads list's ask pages among them, so the row of the
      // record the reader wrote in counts the write.
      const card = await waitFor(() => {
        const found = askCard(OPEN_ASK?.id ?? "");
        expect(found, "the question's record draws no card").toBeTruthy();
        return found as HTMLElement;
      });
      await waitFor(() => expect(drawn.client.isFetching()).toBe(0));
      const asksBefore = sent.asks;
      const field = card.querySelector<HTMLTextAreaElement>("[data-ask-answer]");
      expect(field, "the card draws no answer box").toBeTruthy();
      await user.click(field as HTMLTextAreaElement);
      await user.paste("The ones its session begins.");
      await user.click(within(card).getByRole("button", { name: ASK_FORM_WORDS.ask_back }));
      await waitFor(() =>
        expect(
          sent.asks,
          "a clarification sent in the card did not read the ask pages again"
        ).toBeGreaterThan(asksBefore)
      );
    } finally {
      create.mockRestore();
      drawn.done();
      window.restore();
    }
  });
});

describe("the renderer of an entry (R9)", () => {
  test("an opened record draws an entry through the outline's renderer, a reference in it read as its target's name", async () => {
    const window = stubWindow(1440);
    const cited = "dispatch://CORE-2/spec#b-r1";
    const name = "the queue's drain";
    const references = spyOn(api, "getReferences").mockImplementation(() => new Promise(() => {}));
    const [planner] = REMARK.replies ?? [];
    answerThreads({
      comments: () => ({
        ...commentsInBody,
        threads: COMMENTS.map((row) =>
          row.comment.id === REMARK.comment.id
            ? {
                ...row,
                replies: (row.replies ?? []).map((reply) =>
                  reply.id === planner?.id
                    ? { ...reply, body: `Read ${cited} **first**.`, body_tree: undefined }
                    : reply
                ),
              }
            : row
        ),
      }),
    });
    const drawn = drawThreads(threadsAt(REMARK.comment.id), {
      published: {
        ...publishedNames(
          new Map([
            [cited, name],
            ["dispatch://CORE-2", "The referenced issue"],
          ])
        ),
        statuses: new Map([["dispatch://CORE-2", "in_progress"]]),
      },
    });
    try {
      const words = () => entry(planner?.id ?? "")?.querySelector(".dispatch-markdown");
      await waitFor(() =>
        expect(words()?.textContent?.replace(/\s+/gu, " ")).toBe(`Read CORE-2 · ${name} first.`)
      );
      expect(words()?.querySelector("strong")?.textContent).toBe("first");
      expect(entry(planner?.id ?? "")?.textContent).not.toContain("dispatch://");
    } finally {
      references.mockRestore();
      drawn.done();
      window.restore();
    }
  });

  test("each reply stands under the entry it answers, at one depth more and to its right", async () => {
    const window = stubWindow(1440);
    answerThreads();
    const root = FIRST_MESSAGE?.message;
    const drawn = drawThreads(threadsAt(root?.id));
    try {
      await waitFor(() => expect(entry(root?.id ?? "")).toBeDefined());
      const fold = within(opened() as HTMLElement).queryByRole("button", {
        name: /^Show [0-9]+ earlier/,
      });
      if (fold !== null) await userEvent.setup().click(fold);
      const drawnEntries = [...document.querySelectorAll<HTMLElement>("[data-thread-entry]")];
      const depthOf = new Map(
        drawnEntries.map((element) => [
          element.getAttribute("data-thread-entry") ?? "",
          Number(element.getAttribute("data-depth")),
        ])
      );
      expect(drawnEntries[0]?.getAttribute("data-thread-entry")).toBe(root?.id ?? "");
      for (const reply of FIRST_MESSAGE?.replies ?? []) {
        const parent = reply.in_reply_to ?? "";
        expect(depthOf.get(reply.id), `${reply.id} stands at another depth`).toBe(
          (depthOf.get(parent) ?? -2) + 1
        );
        const order = drawnEntries.map((element) => element.getAttribute("data-thread-entry"));
        expect(order.indexOf(reply.id), `${reply.id} stands above its entry`).toBeGreaterThan(
          order.indexOf(parent)
        );
      }
    } finally {
      drawn.done();
      window.restore();
    }
  });
});

/** Asserts that `field` is drawn as the new page's field (`MentionComposer`'s `TONES.page.field`):
 *  the page's paper inside its hairline, in its ink, and not `main`'s recessed input, which the
 *  field draws where its host hands no palette (`MentionField`). */
function expectPageField(field: HTMLElement, which: string): void {
  expect(field, `${which} draws no field of the new page`).toHaveClass(
    pageHairBorder,
    pagePaperBg,
    pageInkText
  );
  expect(field, `${which} draws main's field`).not.toHaveClass(inputClasses(true));
}

describe("the new page's palette (R9, root R42)", () => {
  test("a settled ask opened in its record draws its record in the new page's palette", async () => {
    const window = stubWindow(1440);
    answerThreads();
    const drawn = drawThreads(threadsAt(SETTLED?.id));
    try {
      const record = await waitFor(() => {
        const found = askCard(SETTLED?.id ?? "")?.querySelector<HTMLElement>(
          `[data-testid="ask-${SETTLED?.id}"]`
        );
        expect(found, "the settled ask draws no record").toBeTruthy();
        return found as HTMLElement;
      });
      // The record takes no panel of its own now: it stands on the card's own ground, as the
      // open body does (CR-2), so its palette is in its words - the page's ink - and it draws
      // neither `main`'s success callout nor a fill or rule of its own.
      expect(record, "the settled ask draws main's success callout").not.toHaveClass(
        calloutSuccessBg
      );
      expect(record, "the settled ask draws a panel of its own").not.toHaveClass(
        pageHairBorder,
        pagePaneBg
      );
      expect(
        record.querySelector(`[class~="${pageInkText}"]`),
        "the settled ask draws no words in the page's ink"
      ).not.toBeNull();
    } finally {
      drawn.done();
      window.restore();
    }
  });

  // The explicit Decline control and its dialog both use the page's palette.
  test("an open question opened in its record draws Decline to answer's dialog in the new page's palette", async () => {
    const window = stubWindow(1440);
    answerThreads();
    const user = userEvent.setup();
    const drawn = drawThreads(threadsAt(OPEN_ASK?.id));
    try {
      const decline = await waitFor(() =>
        within(askCard(OPEN_ASK?.id ?? "") as HTMLElement).getByRole("button", {
          name: ASK_DECLINE_WORDS.decline,
        })
      );
      expect(decline, "Decline to answer is not the new page's").toHaveClass(pageInkText);
      expect(decline, "Decline to answer draws main's border").not.toHaveClass(borderDefault);
      await user.click(decline);
      const dialog = await within(document.body).findByRole("dialog", {
        name: ASK_DECLINE_WORDS.decline,
      });
      const cancel = within(dialog).getByRole("button", { name: ASK_DECLINE_WORDS.cancel });
      // Cancel is the page's line rule and its muted words, where `main`'s palette draws its
      // secondary button (`DeclineControl`'s `TONES`).
      expect(cancel, "Cancel is not the new page's").toHaveClass(pageLineBorder, pageMutedText);
      expect(cancel, "Cancel draws main's border").not.toHaveClass(borderDefault);
    } finally {
      drawn.done();
      window.restore();
    }
  });

  test("the box at the foot of a comment thread and the reader's comment opened to edit draw their composer in the new page's palette", async () => {
    const window = stubWindow(1440);
    answerThreads();
    const user = userEvent.setup();
    const drawn = drawThreads(threadsAt(REMARK.comment.id));
    try {
      await waitFor(() => expect(box("foot")).toBeDefined());
      expectPageField(replyField("foot"), "the box at the foot");
      await user.click(
        within(entry(REMARK.comment.id) as HTMLElement).getByRole("button", {
          name: CONTROL_LABELS.edit,
        })
      );
      expectPageField(
        within(entry(REMARK.comment.id) as HTMLElement).getByRole("textbox", {
          name: "Edit comment",
        }),
        "the comment opened to edit"
      );
    } finally {
      drawn.done();
      window.restore();
    }
  });
});

/** The reader's post, whose second block the planner's reply quotes: a thread of the comment
 *  route's second page. */
const POST = ((commentsInBeforeBody as unknown as CommentThreadPage).threads ?? []).find((row) =>
  row.comment.body.startsWith("The list reads three routes")
);
/** The reader's message, whose second block the tester's reply quotes. */
const QUOTED_MESSAGE = MESSAGES.find((row) =>
  row.message.body.startsWith("The row draws its first line")
);

/** The opened record's link to its node, where it draws one. */
const nodeLinkOf = () =>
  opened()?.querySelector<HTMLAnchorElement>("[data-thread-node-link]") ?? undefined;

/** Waits for the opened record to draw its link to its node, and answers it. */
function drawnNodeLink(record: string): Promise<HTMLAnchorElement> {
  return waitFor(() => {
    const link = nodeLinkOf();
    expect(link, `the record ${record} draws no link to its node`).toBeDefined();
    return link as HTMLAnchorElement;
  });
}

describe("the link of a record on text to its node (R8)", () => {
  test("a comment record that a reply with a quote begins links to the post, and a press follows it to the post's address", async () => {
    const window = stubWindow(1440);
    const quoting = POST?.replies?.find((reply) => (reply.reply_block?.quote ?? "") !== "");
    if (POST === undefined || quoting === undefined) {
      throw new Error("The fixtures hold no post with a quoting reply.");
    }
    // The post's thread stands on All's first page, so the record opens with no lookup.
    answerThreads({ comments: () => ({ ...commentsInBody, threads: [...COMMENTS, POST] }) });
    const user = userEvent.setup();
    const drawn = drawThreads(threadsAt(quoting.id));
    try {
      const link = await drawnNodeLink(quoting.id);
      const post = `/issues/${KEY}/comments/${POST.comment.id}`;
      expect(link.textContent).toBe(THREADS_WORDS.open_in_conversation);
      expect(link.getAttribute("href")).toBe(post);
      expect(link, "the link is not drawn in the page's muted words").toHaveClass(pageMutedText);
      await user.click(link);
      expect(drawn.address(), "a press on the link moved the address elsewhere").toBe(post);
    } finally {
      drawn.done();
      window.restore();
    }
  });

  test("a message record that a reply with a quote begins links to the message it answers", async () => {
    const window = stubWindow(1440);
    const quoting = QUOTED_MESSAGE?.replies?.[0];
    if (QUOTED_MESSAGE === undefined || quoting === undefined) {
      throw new Error("The fixtures hold no message with a quoting reply.");
    }
    answerThreads();
    const drawn = drawThreads(threadsAt(quoting.id));
    try {
      const link = await drawnNodeLink(quoting.id);
      expect(link.textContent).toBe(THREADS_WORDS.open_in_conversation);
      expect(link.getAttribute("href")).toBe(
        `/issues/${KEY}/messages/${QUOTED_MESSAGE.message.id}`
      );
    } finally {
      drawn.done();
      window.restore();
    }
  });

  test("a record on no text, and a comment on text whose link is owed, draw no link", async () => {
    const window = stubWindow(1440);
    answerThreads();
    try {
      // The comment on the spec's text links to no node: its link is owed until
      // dispatch://INFRA-1253's node anchor is on the base.
      for (const id of [REMARK.comment.id, TEXT.comment.id]) {
        const drawn = drawThreads(threadsAt(id));
        try {
          await waitFor(() => expect(entry(id), `the record ${id} is not drawn`).toBeDefined());
          expect(nodeLinkOf(), `the record ${id} draws a link to a node`).toBeUndefined();
        } finally {
          drawn.done();
        }
      }
    } finally {
      window.restore();
    }
  });
});

describe("the approved record frame (REC, BOX, U2 to U5)", () => {
  test("a note folds after two replies, reverses beside its one box, and keeps that order when opened again", async () => {
    const captured = noteBody as MessageRead;
    const record = capturedRecord({
      ...captured,
      message: { ...captured.message, body: "The root note." },
      replies:
        captured.replies?.map((post, index) => ({ ...post, body: `Reply ${index + 1}.` })) ?? null,
    });
    const user = userEvent.setup();
    let view = drawOpenedRecord(record);
    try {
      expect(view.container.querySelector("[data-thread-kind]")?.textContent).toBe("Note");
      expect(view.getAllByRole("textbox")).toHaveLength(1);
      expect(view.getByText(ANSWER_LINES.threads_no_agent)).toBeTruthy();
      expect(view.container.querySelectorAll("[data-thread-entry]")).toHaveLength(3);
      const fold = view.getByRole("button", { name: "Show 3 earlier replies" });
      await user.click(fold);
      const ids = () =>
        [...view.container.querySelectorAll("[data-thread-entry]")].map((entry) =>
          entry.getAttribute("data-thread-entry")
        );
      expect(ids()).toEqual([record.root.id, ...record.replies.map((post) => post.id)]);
      expect(fold).toHaveAccessibleName("Show fewer replies");
      const field = view.getByRole("textbox", { name: CONTROL_LABELS.reply });
      expect(field).toHaveAttribute("rows", "2");
      expect(field).toHaveClass("h-24");
      const last = entry(record.replies.at(-1)?.id ?? "");
      expect(last?.compareDocumentPosition(box("foot") as Node) ?? 0).toBe(4);
      await user.click(view.getByRole("button", { name: "Thread order: Oldest first" }));
      expect(ids()).toEqual([
        record.root.id,
        ...[...record.replies].reverse().map((post) => post.id),
      ]);
      expect(
        (box("foot") as HTMLElement).compareDocumentPosition(
          entry(record.replies.at(-1)?.id ?? "") as Node
        )
      ).toBe(4);
      expect(view.getAllByRole("textbox")).toHaveLength(1);
      view.unmount();
      view = drawOpenedRecord(record);
      expect(view.getByRole("button", { name: "Thread order: Newest first" })).toBeTruthy();
    } finally {
      view.unmount();
    }
  });

  test("the fold's words, folded and unfolded, are declared words of the page (content U3, U7)", async () => {
    const captured = noteBody as MessageRead;
    const record = capturedRecord({
      ...captured,
      replies:
        captured.replies?.map((post, index) => ({ ...post, body: `Reply ${index + 1}.` })) ?? null,
    });
    const user = userEvent.setup();
    const view = drawOpenedRecord(record);
    try {
      const fold = view.getByRole("button", { name: /^Show \d+ earlier repl(y|ies)$/ });
      // The count is a number, which the page's list declares no word for.
      const undeclared = () =>
        wordsIn(fold.textContent ?? "").filter(
          (word) => !/^\d+$/.test(word) && !DECLARED_WORDS.includes(word)
        );
      expect(undeclared(), "the folded replies' control draws undeclared words").toEqual([]);
      await user.click(fold);
      expect(fold).toHaveAccessibleName("Show fewer replies");
      expect(undeclared(), "the unfolded replies' control draws undeclared words").toEqual([]);
    } finally {
      view.unmount();
    }
  });

  test("an entry puts its unread dot between the card avatar and byline, with controls on the byline and words on the named indent", async () => {
    answerThreads();
    const view = drawThreads(threadsAt(REMARK.comment.id));
    try {
      await waitFor(() =>
        expect(
          entry(REMARK.replies?.[0]?.id ?? "")?.querySelector(
            '[role="img"][aria-label="Unread"]'
          ) ?? null
        ).not.toBeNull()
      );
      const root = entry(REMARK.comment.id) as HTMLElement;
      expect(root.querySelector('[aria-label="Unread"]')).toBeNull();
      const reply = entry(REMARK.replies?.[0]?.id ?? "") as HTMLElement;
      const avatar = reply.querySelector("[data-ask-avatar]") as HTMLElement;
      const dot = within(reply).getByRole("img", { name: THREADS_WORDS.unread });
      const byline = reply.querySelector("[data-thread-byline]") as HTMLElement;
      expect(avatar.compareDocumentPosition(dot)).toBe(4);
      expect(dot.compareDocumentPosition(byline)).toBe(4);
      expect(
        byline.contains(within(reply).getByRole("button", { name: CONTROL_LABELS.reply }))
      ).toBe(true);
      expect(reply.querySelector("[data-thread-words]")).toHaveClass("ml-7");
      expect(reply).toHaveClass("ml-[calc(var(--row-depth)*28px)]");
    } finally {
      view.done();
    }
  });

  test("a record the reader never wrote in dots the writes its row counts: past the reader's last read among the newest events", async () => {
    // The colleague's message (seq 66) and the reviewer's reply (seq 82); the reader last read
    // the issue at seq 81, and holds no row of this thread in me/replies.
    const message = "882e100d-e465-4fa9-9ca7-cfb30d704e00";
    const reply = "9ce9c29b-90d0-4aac-8b58-40a7f9d13c99";
    answerThreads();
    const view = drawThreads(threadsAt(message));
    try {
      await waitFor(() =>
        expect(
          entry(reply)?.querySelector('[role="img"][aria-label="Unread"]') ?? null,
          "the reply the row counts carries no dot"
        ).not.toBeNull()
      );
      expect(
        document.querySelector(`[data-thread-row="${message}"] [data-thread-mark]`)?.textContent
      ).toBe("1");
      expect(entry(message)?.querySelector('[aria-label="Unread"]')).toBeNull();
    } finally {
      view.done();
    }
  });

  for (const [name, capture, deleted] of [
    ["changed", changedBody.thread, false],
    ["deleted", deletedBody.thread, true],
  ] as const) {
    test(`a comment on ${name} text keeps its quote and document, with only the valid document links`, async () => {
      const thread = capture as CommentThreadRow;
      const artifact = ISSUE.artifacts?.[0];
      if (artifact === undefined || thread.comment.anchor === null)
        throw new Error("The fixtures hold no document anchor.");
      const record = capturedRecord({
        ...thread,
        comment: {
          ...thread.comment,
          body: "The comment.",
          anchor: { ...thread.comment.anchor, artifact_id: artifact.id, block_deleted: deleted },
        },
        replies: thread.replies?.map((post) => ({ ...post, body: "A reply." })) ?? null,
      });
      const view = drawOpenedRecord(record);
      const user = userEvent.setup();
      try {
        expect(view.getByText(thread.comment.anchor.quote)).toBeTruthy();
        const documentName = view.getByText(artifact.name);
        expect(documentName.closest("[data-thread-quote-links]")?.textContent).toContain(
          `in ${artifact.name}`
        );
        const documentLink = documentName.closest("a");
        if (deleted) expect(documentLink).toBeNull();
        else {
          expect(documentLink).toHaveAccessibleName(artifact.name);
        }
        expect(view.container.querySelector("[data-thread-state]")?.textContent).toBe(
          deleted ? THREADS_WORDS.row_states.deleted : undefined
        );
        expect(view.queryAllByText(THREADS_WORDS.row_states.changed)).toHaveLength(deleted ? 0 : 1);
        const original = view.queryByRole("link", { name: THREADS_WORDS.original_text });
        if (deleted) expect(original).toBeNull();
        else expect(original?.getAttribute("href")).toContain(`v=${thread.comment.anchor.version}`);
        await user.click(view.getByRole("button", { name: THREADS_WORDS.more }));
        expect(view.queryByRole("link", { name: THREADS_WORDS.open_document }) === null).toBe(
          deleted
        );
      } finally {
        view.unmount();
      }
    });
  }

  test("a long quote expands from its six-line clamp and can fold again", async () => {
    const source = changedBody.thread as CommentThreadRow;
    if (source.comment.anchor === null) throw new Error("The captured comment has no anchor.");
    const words = Array.from({ length: 10 }, (_, index) => `Quoted line ${index + 1}.`).join("\n");
    const record = capturedRecord({
      ...source,
      comment: {
        ...source.comment,
        body: "The comment.",
        anchor: { ...source.comment.anchor, quote: words, block_deleted: false },
      },
      replies: [],
    });
    const view = drawOpenedRecord(record);
    try {
      const quote = view.container.querySelector("[data-thread-quote]") as HTMLElement;
      Object.defineProperty(quote, "clientHeight", {
        configurable: true,
        get: () => (quote.classList.contains("line-clamp-6") ? 120 : 200),
      });
      Object.defineProperty(quote, "scrollHeight", { configurable: true, value: 200 });
      act(() => window.dispatchEvent(new Event("resize")));
      expect(quote).toHaveClass("line-clamp-6");
      const user = userEvent.setup();
      await user.click(view.getByRole("button", { name: THREADS_WORDS.whole_quote }));
      expect(quote).not.toHaveClass("line-clamp-6");
      expect(quote.textContent).toContain("Quoted line 10.");
      await user.click(view.getByRole("button", { name: THREADS_WORDS.fewer_quote }));
      expect(quote).toHaveClass("line-clamp-6");
    } finally {
      view.unmount();
    }
  });

  test("a resolved captured comment names its resolver under the replies, and More offers Reopen", async () => {
    const captured = resolvedBody[0] as CommentThreadRow;
    const record = capturedRecord({
      ...captured,
      comment: { ...captured.comment, body: "Resolved comment." },
      replies: captured.replies?.map((post) => ({ ...post, body: "The reply." })) ?? null,
    });
    const view = drawOpenedRecord(record);
    try {
      expect(view.container.querySelector("[data-thread-state]")?.textContent).toBe("Resolved");
      expect(view.getByText(THREADS_WORDS.resolved_by)).toBeTruthy();
      await userEvent.setup().click(view.getByRole("button", { name: THREADS_WORDS.more }));
      expect(view.getByRole("button", { name: THREADS_WORDS.reopen })).toBeTruthy();
      expect(view.getAllByRole("textbox")).toHaveLength(1);
    } finally {
      view.unmount();
    }
  });

  test("a deleted entry keeps its deleted line but has no Reply or Edit", async () => {
    const captured = ((commentsInBeforeBody as CommentThreadPage).threads ?? []).find((row) =>
      row.comment.id.startsWith("c36ac28f")
    );
    if (captured === undefined) throw new Error("The captured pages hold no deleted reply.");
    const record = capturedRecord(captured);
    const view = drawOpenedRecord(record);
    try {
      const deleted = record.replies.find((post) => post.deleted_at !== null);
      if (deleted === undefined) throw new Error("The captured record has no deleted entry.");
      const drawn = entry(deleted.id) as HTMLElement;
      expect(drawn.textContent).toMatch(/deleted/i);
      expect(within(drawn).queryByRole("button", { name: CONTROL_LABELS.reply })).toBeNull();
      expect(within(drawn).queryByRole("button", { name: CONTROL_LABELS.edit })).toBeNull();
    } finally {
      view.unmount();
    }
  });

  test("Threads turns the card's picture runs on for a settled question and its replies", async () => {
    if (SETTLED === undefined) throw new Error("The captured pages hold no settled question.");
    const run = pictureRun(["one", "two"]);
    const read = {
      ask: { ...SETTLED, question: run, question_tree: undefined },
      ...SETTLED.thread,
      replies: SETTLED.thread.replies.map((reply) => ({
        ...reply,
        body: run,
        body_tree: undefined,
      })),
    } as AskRead;
    const summary = spyOn(api, "getIssueSummary").mockImplementation(() => new Promise(() => {}));
    const references = spyOn(api, "getReferences").mockImplementation(() => new Promise(() => {}));
    answerThreads();
    const view = drawOpenedRecord(capturedRecord(read), { ask: read });
    try {
      await waitFor(() =>
        expect(view.container.querySelectorAll("[data-picture-run]").length).toBeGreaterThan(1)
      );
      const card = view.container.querySelector("[data-ask-card]") as HTMLElement;
      expect(card).toHaveAttribute("data-ask-card", SETTLED.id);
      expect(view.container.querySelectorAll("[data-thread-record-head]")).toHaveLength(0);
      expect(card.querySelector("[data-reply] [data-picture-run]")).not.toBeNull();
      expect(card.querySelector("[data-testid] [data-picture-run]")).not.toBeNull();
      expect(within(card).getAllByRole("textbox")).toHaveLength(1);
    } finally {
      view.unmount();
      summary.mockRestore();
      references.mockRestore();
    }
  });

  test("the captured approval and block question retain the card's own kind and one box", async () => {
    const approval = approvalBody as AskRead;
    const decision = decisionsBody[0];
    if (decision === undefined) throw new Error("No captured block question exists.");
    for (const [read, kind] of [
      [approval, "Approval request"],
      [{ ask: decision, ...decision.thread } as AskRead, "Decision"],
    ] as const) {
      const clean = {
        ...read,
        ask: {
          ...read.ask,
          question: "The question.",
          referenced_by_count: 0,
          answer: read.ask.answer === null ? null : { ...read.ask.answer, text: null },
        },
        replies: read.replies?.map((reply) => ({ ...reply, body: "The reply." })),
      } as AskRead;
      answerThreads();
      const references = spyOn(api, "getReferences").mockImplementation(
        () => new Promise(() => {})
      );
      const summary = spyOn(api, "getIssueSummary").mockImplementation(() => new Promise(() => {}));
      // The captured approval covers two documents, and the card reads the second one's place
      // for its link (`AskApprovalLink`'s `CoveredDocumentLink`); its words stand until then.
      const artifact = spyOn(api, "getArtifact").mockImplementation(() => new Promise(() => {}));
      const client = signedInAsReader(newQueryClient());
      client.setQueryData(["artifact", decision.block_artifact.id, "text-with-blocks"], {
        blocks: [],
        markdown: clean.ask.question,
        token: "",
        unsettled: true,
        version: null,
      });
      const view = drawOpenedRecord(capturedRecord(clean), { ask: clean, client });
      try {
        await waitFor(() =>
          expect(
            view.container.querySelector("[data-ask-kind]")?.getAttribute("data-ask-kind")
          ).toBe(kind === "Decision" ? "decision" : "approval")
        );
        expect(view.container.querySelector("[data-ask-kind]")?.textContent).toContain(kind);
        expect(view.getAllByRole("textbox")).toHaveLength(1);
        expect(view.container.querySelectorAll("[data-thread-record-head]")).toHaveLength(0);
      } finally {
        view.unmount();
        references.mockRestore();
        summary.mockRestore();
        artifact.mockRestore();
      }
    }
  });

  test("Dismiss uses the displayed row version, then Move to Inbox restores the same thread", async () => {
    const row = (repliesBody as MyRepliesResponse).rows?.find(
      (row) => row.thread_id === REMARK.comment.id
    );
    if (row === undefined) throw new Error("The captured unread set has no remark.");
    let dismissed = false;
    const reads = spyOn(api, "listMyReplies").mockImplementation(async (params) => ({
      ...repliesBody,
      rows: params?.state === (dismissed ? "dismissed" : "inbox") ? [row] : [],
      total: 1,
    }));
    const write = answerInboxDismisses().mockImplementation(async (body) => {
      dismissed = body.restore !== true;
      return { dismissed: 1 };
    });
    const record = capturedRecord(REMARK);
    const view = drawOpenedRecord(record, { seedInbox: false });
    const user = userEvent.setup();
    try {
      await user.click(await view.findByRole("button", { name: THREADS_WORDS.dismiss }));
      await view.findByRole("button", { name: THREADS_WORDS.restore_inbox });
      expect(write.mock.calls[0]?.[0]).toEqual({
        threads: [`reply:${record.thread}`],
        seen_replies: { [`reply:${record.thread}`]: { version: row.version } },
      });
      await user.click(view.getByRole("button", { name: THREADS_WORDS.restore_inbox }));
      await view.findByRole("button", { name: THREADS_WORDS.dismiss });
      expect(write.mock.calls[1]?.[0]).toEqual({
        threads: [`reply:${record.thread}`],
        restore: true,
      });
      expect(reads.mock.calls.every(([params]) => params?.issue === ISSUE.key)).toBe(true);
    } finally {
      view.unmount();
      reads.mockRestore();
      write.mockRestore();
    }
  });

  test("a dismissed record on page two restores through the write store and reuses issue pages across record openings", async () => {
    const captured = repliesBody as MyRepliesResponse;
    const target = captured.rows?.find((row) => row.thread_id === REMARK.comment.id);
    const other = captured.rows?.find((row) => row.thread_id === TEXT.comment.id);
    if (target === undefined || other === undefined)
      throw new Error("The captured Inbox rows are missing.");
    const next = "dismissed-page-two";
    let inInbox = false;
    const reads = spyOn(api, "listMyReplies").mockImplementation(async (params) => {
      if (params.state === "inbox")
        return {
          ...captured,
          rows: inInbox ? [target] : [],
          total: inInbox ? 1 : 0,
          next_cursor: undefined,
        };
      if (params.state === "dismissed") {
        if (params.cursor === undefined)
          return {
            ...captured,
            rows: [other],
            total: 1,
            next_cursor: inInbox ? undefined : next,
          };
        if (params.cursor === next)
          return {
            ...captured,
            rows: inInbox ? [] : [target],
            total: inInbox ? 0 : 1,
            next_cursor: inInbox ? undefined : "unneeded-page-three",
          };
        throw new Error("The test received an unexpected dismissed cursor.");
      }
      return { ...captured, rows: [], total: 0, next_cursor: undefined };
    });
    const write = answerInboxDismisses().mockImplementation(async (body) => {
      inInbox = body.restore === true;
      return { dismissed: 1 };
    });
    const targetRecord = capturedRecord(REMARK);
    let view = drawOpenedRecord(targetRecord, { seedInbox: false });
    const user = userEvent.setup();
    try {
      await view.findByRole("button", { name: THREADS_WORDS.restore_inbox });
      expect(
        reads.mock.calls
          .filter(([params]) => params.state === "dismissed")
          .map(([params]) => params.cursor)
      ).toEqual([undefined, next]);
      expect(reads.mock.calls.every(([params]) => params.issue === ISSUE.key)).toBe(true);
      const cachedReads = reads.mock.calls.length;
      view.unmount();
      view = drawOpenedRecord(capturedRecord(TEXT), { client: view.client, seedInbox: false });
      await view.findByRole("button", { name: THREADS_WORDS.restore_inbox });
      expect(reads.mock.calls).toHaveLength(cachedReads);
      view.unmount();
      view = drawOpenedRecord(targetRecord, { client: view.client, seedInbox: false });
      await view.findByRole("button", { name: THREADS_WORDS.restore_inbox });
      expect(reads.mock.calls).toHaveLength(cachedReads);
      await user.click(view.getByRole("button", { name: THREADS_WORDS.restore_inbox }));
      await view.findByRole("button", { name: THREADS_WORDS.dismiss });
      expect(write.mock.calls[0]?.[0]).toEqual({
        restore: true,
        threads: [`reply:${targetRecord.thread}`],
      });
      expect(write.mock.calls[0]?.[1]).toEqual(keyedAttempt);
      await user.click(view.getByRole("button", { name: THREADS_WORDS.dismiss }));
      await view.findByRole("button", { name: THREADS_WORDS.restore_inbox });
      expect(write.mock.calls[1]?.[0]).toEqual({
        threads: [`reply:${targetRecord.thread}`],
        seen_replies: { [`reply:${targetRecord.thread}`]: { version: target.version } },
      });
    } finally {
      view.unmount();
      reads.mockRestore();
      write.mockRestore();
    }
  });

  test("a repeated dismissed cursor stops paging and reports an unreadable Inbox state", async () => {
    const captured = repliesBody as MyRepliesResponse;
    const other = captured.rows?.find((row) => row.thread_id === TEXT.comment.id);
    if (other === undefined) throw new Error("The captured Inbox row is missing.");
    const reads = spyOn(api, "listMyReplies").mockImplementation(async (params) => ({
      ...captured,
      rows: params.state === "dismissed" ? [other] : [],
      total: params.state === "dismissed" ? 1 : 0,
      next_cursor: params.state === "dismissed" ? "repeated-cursor" : undefined,
    }));
    const view = drawOpenedRecord(capturedRecord(REMARK), { seedInbox: false });
    try {
      await view.findByText(ANSWER_LINES.threads_inbox_unreadable);
      expect(
        reads.mock.calls
          .filter(([params]) => params.state === "dismissed")
          .map(([params]) => params.cursor)
      ).toEqual([undefined, "repeated-cursor"]);
      expect(view.queryByRole("button", { name: THREADS_WORDS.dismiss })).toBeNull();
      expect(view.queryByRole("button", { name: THREADS_WORDS.restore_inbox })).toBeNull();
    } finally {
      view.unmount();
      reads.mockRestore();
    }
  });

  test("a failed Inbox-state read is shown without guessing Dismiss or Move to Inbox", async () => {
    const reads = spyOn(api, "listMyReplies").mockRejectedValue(new Error("The read failed."));
    const view = drawOpenedRecord(capturedRecord(REMARK), { seedInbox: false });
    try {
      await view.findByText(ANSWER_LINES.threads_inbox_unreadable);
      expect(view.queryByRole("button", { name: THREADS_WORDS.dismiss })).toBeNull();
      expect(view.queryByRole("button", { name: THREADS_WORDS.restore_inbox })).toBeNull();
      expect(view.getByRole("button", { name: CONTROL_LABELS.retry })).toBeTruthy();
    } finally {
      view.unmount();
      reads.mockRestore();
    }
  });

  // dispatch://INFRA-6935/comment/86d41ab4-8e3e-4c89-87ac-ce6fa4e84170: the head takes the
  // record's Inbox state from a read the page holds where one answers, and reads the issue's two
  // Inbox-state lists only where none does.
  describe("the Inbox state from a read the page holds (REC-2)", () => {
    /** The captured unread set (`replies-limit-200.json`), holding `rows`. */
    const unreadHolding = (rows: MyReplyRow[]): MyRepliesResponse => ({
      ...(repliesBody as MyRepliesResponse),
      rows,
      total: rows.length,
    });

    /** The captured unread row of the reader's remark, which the remark's Dismiss names. */
    function remarkRow(): MyReplyRow {
      const row = (repliesBody as MyRepliesResponse).rows?.find(
        (one) => one.thread_id === REMARK.comment.id
      );
      if (row === undefined) throw new Error("The captured unread set has no remark.");
      return row;
    }

    /** A client signed in as the reader whose Waiting on me read (`dashboardRepliesQuery`, which
     *  Threads sends on its cold load) holds `rows`. */
    function holdingWaitingOnMe(rows: MyReplyRow[]) {
      const client = signedInAsReader(newQueryClient());
      client.setQueryData(dashboardRepliesQuery(ISSUE.key).queryKey, unreadHolding(rows));
      return client;
    }

    /** The states of the issue's Inbox-state reads among a `listMyReplies` spy's calls. */
    function inboxStateReads(calls: readonly (readonly [{ readonly state?: string }])[]): string[] {
      return calls.flatMap(([params]) =>
        params.state === "inbox" || params.state === "dismissed" ? [params.state] : []
      );
    }

    test("a held unread row with no dismissal mark draws Dismiss and sends no Inbox-state read", async () => {
      const row = remarkRow();
      expect(row.dismissed_at, "the captured remark row carries a dismissal mark").toBeUndefined();
      const reads = spyOn(api, "listMyReplies").mockResolvedValue(unreadHolding([]));
      const view = drawOpenedRecord(capturedRecord(REMARK), {
        client: holdingWaitingOnMe([row]),
        seedInbox: false,
      });
      try {
        await view.findByRole("button", { name: THREADS_WORDS.dismiss });
        await waitFor(() => expect(view.client.isFetching()).toBe(0));
        expect(view.queryByRole("button", { name: THREADS_WORDS.restore_inbox })).toBeNull();
        expect(inboxStateReads(reads.mock.calls)).toEqual([]);
      } finally {
        view.unmount();
        reads.mockRestore();
      }
    });

    test("a held row with a dismissal mark draws Move to Inbox and sends no Inbox-state read", async () => {
      const row = { ...remarkRow(), dismissed_at: "2026-11-26T12:00:00Z" };
      const reads = spyOn(api, "listMyReplies").mockResolvedValue(unreadHolding([]));
      const view = drawOpenedRecord(capturedRecord(REMARK), {
        client: holdingWaitingOnMe([row]),
        seedInbox: false,
      });
      try {
        await view.findByRole("button", { name: THREADS_WORDS.restore_inbox });
        await waitFor(() => expect(view.client.isFetching()).toBe(0));
        expect(view.queryByRole("button", { name: THREADS_WORDS.dismiss })).toBeNull();
        expect(inboxStateReads(reads.mock.calls)).toEqual([]);
      } finally {
        view.unmount();
        reads.mockRestore();
      }
    });

    test("with no held answer, each of the issue's two Inbox-state reads is sent once and the head draws from them", async () => {
      const row = remarkRow();
      // The remark is in no unread read the page holds, and the issue's dismissed list holds it.
      const reads = spyOn(api, "listMyReplies").mockImplementation(async (params) =>
        unreadHolding(params.state === "dismissed" ? [row] : [])
      );
      const view = drawOpenedRecord(capturedRecord(REMARK), { seedInbox: false });
      try {
        await view.findByRole("button", { name: THREADS_WORDS.restore_inbox });
        await waitFor(() => expect(view.client.isFetching()).toBe(0));
        expect(inboxStateReads(reads.mock.calls).sort()).toEqual(["dismissed", "inbox"]);
        expect(reads.mock.calls.every(([params]) => params.issue === ISSUE.key)).toBe(true);
      } finally {
        view.unmount();
        reads.mockRestore();
      }
    });

    test("after the read mark's PUT empties the unread read, the head keeps its control and sends no Inbox-state read", async () => {
      const row = remarkRow();
      let marked = false;
      // Every unread read holds the remark until its read mark lands, and none holds it after.
      const reads = spyOn(api, "listMyReplies").mockImplementation(async () =>
        unreadHolding(marked ? [] : [row])
      );
      const control = installIntersectionObserver();
      const mark = answerThreadReads().mockImplementation(async () => {
        marked = true;
      });
      const view = drawOpenedRecord(capturedRecord(REMARK), {
        client: holdingWaitingOnMe([row]),
        seedInbox: false,
      });
      const unreadKey = myRepliesOwnerQuery({ issue: ISSUE.key }).queryKey;
      try {
        await view.findByRole("button", { name: THREADS_WORDS.dismiss });
        // The read mark's own read lists the remark, so the mark watches its newest entry.
        act(() => {
          view.client.setQueryData(unreadKey, unreadHolding([row]));
        });
        const foot = await watchedFoot(control);
        jest.useFakeTimers();
        await dwellOn(control, foot);
        realClock();
        await waitFor(() => expect(mark).toHaveBeenCalledTimes(1));
        // The mark that landed reads the unread threads again, which no longer hold the remark.
        await waitFor(() => expect(view.client.getQueryData(unreadKey)?.rows).toEqual([]));
        await waitFor(() => expect(view.client.isFetching()).toBe(0));
        expect(view.getByRole("button", { name: THREADS_WORDS.dismiss })).toBeTruthy();
        expect(view.queryByText(THREADS_WORDS.inbox_loading)).toBeNull();
        expect(inboxStateReads(reads.mock.calls)).toEqual([]);
      } finally {
        restoreClock();
        view.unmount();
        reads.mockRestore();
        mark.mockRestore();
        control.restore();
      }
    });

    test("a Dismiss press over a held row changes the control to Move to Inbox", async () => {
      const row = remarkRow();
      // A dismissal marks the thread read, so no unread read holds it once the press lands.
      const reads = spyOn(api, "listMyReplies").mockResolvedValue(unreadHolding([]));
      const write = answerInboxDismisses().mockResolvedValue({ dismissed: 1 });
      const record = capturedRecord(REMARK);
      const view = drawOpenedRecord(record, {
        client: holdingWaitingOnMe([row]),
        seedInbox: false,
      });
      const user = userEvent.setup();
      try {
        await user.click(await view.findByRole("button", { name: THREADS_WORDS.dismiss }));
        await view.findByRole("button", { name: THREADS_WORDS.restore_inbox });
        expect(write.mock.calls.map(([body]) => body)).toEqual([
          {
            threads: [`reply:${record.thread}`],
            seen_replies: { [`reply:${record.thread}`]: { version: row.version } },
          },
        ]);
        await waitFor(() => expect(view.client.isFetching()).toBe(0));
        expect(view.getByRole("button", { name: THREADS_WORDS.restore_inbox })).toBeTruthy();
        expect(view.queryByRole("button", { name: THREADS_WORDS.dismiss })).toBeNull();
        expect(inboxStateReads(reads.mock.calls)).toEqual([]);
      } finally {
        view.unmount();
        reads.mockRestore();
        write.mockRestore();
      }
    });
  });
});

test("a reply that lands below the screen offers a jump, without moving the reader before the press", async () => {
  answerThreads();
  const rectangle = Element.prototype.getBoundingClientRect;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return this.getAttribute("data-thread-entry") === "reply-offscreen"
      ? new DOMRect(0, 2000, 600, 100)
      : rectangle.call(this);
  });
  const scroll = spyOn(readersPlace, "placeInView").mockImplementation(() => {});
  const view = drawThreads(threadsAt(REMARK.comment.id));
  try {
    await waitFor(() => expect(entry(REMARK.comment.id)).toBeDefined());
    scroll.mockClear();
    const post = REMARK.replies?.[0];
    if (post === undefined) throw new Error("No captured reply exists.");
    act(() =>
      view.client.setQueryData(ALL_COMMENT_PAGES, (data) =>
        data === undefined
          ? data
          : {
              ...data,
              pages: data.pages.map((page) => ({
                ...page,
                threads:
                  page.threads?.map((row) =>
                    !("comment" in row) || row.comment.id !== REMARK.comment.id
                      ? row
                      : {
                          ...row,
                          replies: [
                            ...(row.replies ?? []),
                            {
                              ...post,
                              id: "reply-offscreen",
                              body: "A new reply.",
                              created_at: "2026-12-01T00:00:00Z",
                            },
                          ],
                        }
                  ) ?? null,
              })),
            }
      )
    );
    const jump = await screen.findByRole("button", { name: THREADS_WORDS.newest_reply });
    expect(scroll).not.toHaveBeenCalled();
    await userEvent.setup().click(jump);
    expect(scroll).toHaveBeenCalledWith(entry("reply-offscreen"), { block: "nearest" });
    expect(screen.queryByRole("button", { name: THREADS_WORDS.newest_reply })).toBeNull();
  } finally {
    view.done();
    scroll.mockRestore();
    rect.mockRestore();
  }
});

test("the record entry renderer lays a run of pictures side by side without replacing the shared picture renderer", async () => {
  const run = pictureRun(["one", "two"]);
  const record = capturedRecord({
    ...REMARK,
    comment: { ...REMARK.comment, body: run, body_tree: undefined },
    replies: [],
  });
  const summary = spyOn(api, "getIssueSummary").mockImplementation(() => new Promise(() => {}));
  const view = drawOpenedRecord(record);
  try {
    await waitFor(() =>
      expect(
        view.container.querySelectorAll("[data-thread-words] [data-dispatch-picture]")
      ).toHaveLength(2)
    );
    expect(view.container.querySelectorAll("[data-thread-words] [data-picture-run]")).toHaveLength(
      1
    );
    expect(
      [...view.container.querySelectorAll("[data-picture-caption]")].map((picture) =>
        picture.getAttribute("data-picture-caption")
      )
    ).toEqual(["one.png", "two.png"]);
  } finally {
    view.unmount();
    summary.mockRestore();
  }
});

test("MSG-1: a role target has the same whole live name in the head, source and To line, with no new registry read", async () => {
  if (FIRST_MESSAGE === undefined || FIRST_MESSAGE.message.target === null) {
    throw new Error("The captured message has no target.");
  }
  const title = "Legion architect · ACME-1196";
  const holder = plannerAgent({
    roles: [FIRST_MESSAGE.message.target.slice("role:".length)],
    session_id: "current-role-holder",
    title,
  });
  const client = signedInAsReader(newQueryClient());
  client.setQueryData(agentsQuery().queryKey, [holder]);
  const list = spyOn(api, "listAgents");
  const view = drawOpenedRecord(capturedRecord(FIRST_MESSAGE), { client });
  const expectName = (name: string) => {
    expect(view.container.querySelector("[data-thread-kind]")?.textContent).toBe(
      `Message to ${name}`
    );
    expect(view.container.querySelector("[data-thread-source]")).toHaveTextContent(name);
    expect(box("foot")).toHaveTextContent(`To ${name}`);
  };
  try {
    expectName(title);
    await act(async () => {
      client.setQueryData(agentsQuery().queryKey, [{ ...holder, title: "The live session title" }]);
    });
    expectName("The live session title");
    await act(async () => {
      client.setQueryData(agentsQuery().queryKey, []);
    });
    expectName(FIRST_MESSAGE.message.target.slice("role:".length));
    expect(list).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    list.mockRestore();
  }
});

test("MSG-1, AG-2: a session target the registry does not list keeps its stamped reply name in the row, head, source and To line until a live title replaces it, with no new registry read, and a reply still goes to that target", async () => {
  const between = (messagesNoneBody as unknown as MessageThreadPage).threads?.[0];
  if (between === undefined) throw new Error("The capture holds no thread between agents.");
  const record = capturedRecord(between);
  // The thread's target is `session:threads-planner`. The captured registry lists other sessions
  // alone, so the target's name is the title stamped on its own reply in the thread.
  const registry = agentsBody.map((entry) => plannerAgent(entry));
  expect(registry.some((agent) => agent.session_id === "threads-planner")).toBe(false);
  const client = signedInAsReader(newQueryClient());
  client.setQueryData(agentsQuery().queryKey, registry);
  const list = spyOn(api, "listAgents");
  const create = spyOn(api, "createMessage").mockReturnValue(new Promise<never>(() => {}));
  const row = render(
    <MemoryRouter>
      <AppProviders client={client}>
        <NoTooltips>
          <ol>
            <ThreadRow
              href={threadsAt(record.id)}
              issueKey={KEY}
              mark={undefined}
              record={record}
            />
          </ol>
        </NoTooltips>
      </AppProviders>
    </MemoryRouter>
  );
  const view = drawOpenedRecord(record, { client });
  const expectName = (name: string) => {
    expect(row.container.querySelector("[data-thread-kind]")?.textContent).toBe(
      `Message to ${name}`
    );
    expect(view.container.querySelector("[data-thread-kind]")?.textContent).toBe(
      `Message to ${name}`
    );
    expect(view.container.querySelector("[data-thread-source]")).toHaveTextContent(
      `${THREADS_WORDS.source_to} ${name}`
    );
    expect(box("foot")).toHaveTextContent(`To ${name}`);
  };
  try {
    expectName("Planner (threads)");
    expect(view.container).not.toHaveTextContent(CONTROL_LABELS.unnamed_author);
    const live = plannerAgent({ roles: [], session_id: "threads-planner", title: "Planner live" });
    await act(async () => {
      client.setQueryData(agentsQuery().queryKey, [...registry, live]);
    });
    expectName("Planner live");
    await act(async () => {
      client.setQueryData(agentsQuery().queryKey, registry);
    });
    expectName("Planner (threads)");
    expect(list).not.toHaveBeenCalled();
    const user = userEvent.setup();
    await user.type(replyField("foot"), "Read the stamped name.");
    await user.click(
      within(box("foot") as HTMLElement).getByRole("button", { name: CONTROL_LABELS.reply })
    );
    await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
    expect(create.mock.calls[0]?.slice(0, 2) as unknown[]).toEqual([
      KEY,
      {
        body: "Read the stamped name.",
        delivery: "aside",
        in_reply_to: "a92a5f53-93cf-41d1-adc0-76b5ad7eb56c",
        target: "session:threads-planner",
      },
    ]);
  } finally {
    view.unmount();
    row.unmount();
    create.mockRestore();
    list.mockRestore();
  }
});

test("a cache-only record author keeps its stamped name without a state mark or registry read", () => {
  const record = capturedRecord({
    ...REMARK,
    comment: {
      ...REMARK.comment,
      author: {
        id: "stopped-architect",
        kind: "session",
        origin: { session_title: "Legion architect · ACME-6165" },
      },
    },
  });
  const list = spyOn(api, "listAgents");
  const view = drawOpenedRecord(record);
  try {
    const byline = view.container.querySelector("[data-thread-source] [data-thread-byline]");
    expect(byline).toHaveTextContent("Legion architect · ACME-6165");
    expect(byline?.querySelector("[data-agent-state]")).toBeNull();
    expect(list).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    list.mockRestore();
  }
});

for (const wrapped of [false, true]) {
  test(`a reply byline ${wrapped ? "hides" : "keeps"} the middle dot when its age ${wrapped ? "wraps" : "shares the name's line"}`, () => {
    const getRects = Element.prototype.getClientRects;
    const rects = spyOn(Element.prototype, "getClientRects").mockImplementation(function (
      this: Element
    ) {
      return this.hasAttribute("data-thread-byline-name")
        ? Object.assign([new DOMRect(0, 0, 100, 12)], { item: () => null })
        : getRects.call(this);
    });
    const getBox = Element.prototype.getBoundingClientRect;
    const boxes = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
      this: Element
    ) {
      if (this.hasAttribute("data-thread-byline-separator")) return new DOMRect(100, 0, 8, 12);
      if (this.tagName === "SPAN" && this.firstElementChild?.tagName === "TIME") {
        return new DOMRect(0, wrapped ? 28 : 0, 100, 12);
      }
      return getBox.call(this);
    });
    const view = drawOpenedRecord(capturedRecord(REMARK));
    try {
      const separator = view.container.querySelector<HTMLElement>("[data-thread-byline-separator]");
      expect(separator?.style.visibility).toBe(wrapped ? "hidden" : "");
      expect(separator?.textContent).toBe(" · ");
    } finally {
      view.unmount();
      boxes.mockRestore();
      rects.mockRestore();
    }
  });
}
