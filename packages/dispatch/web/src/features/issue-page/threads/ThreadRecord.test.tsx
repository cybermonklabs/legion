import { afterEach, beforeAll, describe, expect, jest, spyOn, test } from "bun:test";
import type {
  CommentHead,
  CommentThreadHeadsPage,
  CommentThreadPage,
  MessageThreadPage,
} from "@legion/contracts";
import { QueryObserver } from "@tanstack/react-query";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";

import { correction, EDITED_AT, expectReadKept } from "../../../__tests__/correction-feed";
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
import { answerRequests } from "../../../__tests__/network";
import { answerThreadReads } from "../../../__tests__/send-answers";
import { api } from "../../../api/client";
import { DispatchQueryClient } from "../../../api/query-client";
import type { CommentWithTrees, Message } from "../../../api/types";
import { compareTimestamps } from "../../../lib/timestamps";
import { calloutSuccessBg, pageHairBorder, pagePaneBg, pagePaperBg } from "../../../theme/classes";
import {
  borderDefault,
  inputClasses,
  pageInkText,
  pageLineBorder,
  pageMutedText,
} from "../../../theme/shell-classes";
import { ASK_DECLINE_WORDS } from "../../ask-body/ask-body-words";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { ANSWER_LINES, CONTROL_LABELS, THREADS_WORDS } from "../page-words";
import { publishedNames } from "../projection-fixture";
import { issueCommentsQuery } from "../useIssueTree";
import asksThreadBody from "./fixtures/asks-thread.json";
import commentsInBody from "./fixtures/comments-in.json";
import commentsInBeforeBody from "./fixtures/comments-in-before.json";
import messageCreatedBody from "./fixtures/message-created.json";
import messagesInBody from "./fixtures/messages-in.json";
import { commentThreadHeadsQuery } from "./thread-reads";
import { answerThreads, drawThreads, KEY, stubWindow, threadsAt } from "./threads-view-fixture";

/**
 * The opened record of Threads over the server's answers captured at the stack base
 * (`fixtures/README.md`): the read mark, the boxes and the send, the renderer its entries are drawn
 * through, and the link of a record on text to its node.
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

/** The newest time of a thread's root and its replies, which its read mark reads through. */
function newestOf(thread: (typeof COMMENTS)[number]): string {
  return [thread.comment, ...(thread.replies ?? [])]
    .map((post) => post.created_at)
    .reduce((newest, at) => (compareTimestamps(at, newest) > 0 ? at : newest));
}

/** A reply's head, without the words its whole-thread read supplies. */
function replyHead(reply: CommentWithTrees): CommentHead {
  return {
    answers: reply.answers,
    ask_id: reply.ask_id,
    author: reply.author,
    created_at: reply.created_at,
    deleted_at: reply.deleted_at,
    id: reply.id,
    issue_key: reply.issue_key,
    reply_to: reply.reply_to,
    words_omitted: true,
  };
}

/** `page` as the server answers it under `replies=heads`, the shape of
 *  `testdata/first_load/comments-threads.replies-heads.json`: every reply of these threads
 *  joins its parent's record - none quotes a parent on no text - so each comes as its head, its
 *  words left out, and each record of the page is held in part. */
function pageWithHeads(page: CommentThreadPage): CommentThreadHeadsPage {
  return {
    ...page,
    threads: (page.threads ?? []).map((row) => ({
      ...row,
      replies: (row.replies ?? []).map(replyHead),
    })),
  };
}

const opened = () => document.querySelector("[data-thread-record]");
const entry = (id: string) =>
  document.querySelector<HTMLElement>(`[data-thread-entry="${id}"]`) ?? undefined;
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
    answerThreads();
    const drawn = drawThreads(threadsAt());
    try {
      await waitFor(() => expect(document.querySelectorAll("[data-thread-row]").length).toBe(20));
      jest.useFakeTimers();
      for (const element of document.querySelectorAll("[data-thread-row]")) {
        act(() => control.show(element));
      }
      await jump(2_000);
      expect(mark).not.toHaveBeenCalled();
      expect(control.observed(), "a row drawn is watched for a read mark").toEqual([]);
    } finally {
      restoreClock();
      drawn.done();
      mark.mockRestore();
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
      const foot = opened()?.querySelector("[data-thread-read]");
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
        // The key Threads reads its comment pages under (`replies=heads`),
        // where a live write lands with the reply whole.
        drawn.client.setQueryData(commentThreadHeadsQuery(KEY).queryKey, (data) =>
          data === undefined
            ? data
            : {
                ...data,
                pages: data.pages.map((page) => ({
                  ...page,
                  threads: (page.threads ?? []).map((row) =>
                    row.comment.id === REMARK.comment.id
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
          name: CONTROL_LABELS.send,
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
        within(box(root?.id ?? "") as HTMLElement).getByText(ANSWER_LINES.sending)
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
        within(box("foot") as HTMLElement).getByRole("button", { name: CONTROL_LABELS.send })
      );
      await within(box("foot") as HTMLElement).findByText(REFUSAL.message);
      expect(replyField("foot").value, "the refusal took the reader's words").toBe("At the foot.");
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

  test("a root edit rereads its whole thread, and its held comments read survives the viewer's edit event and keeps the saved body and edit mark", async () => {
    const window = stubWindow(1440);
    answerThreads();
    const user = userEvent.setup();
    const body = "The daemon has its own row.";
    const first = Promise.withResolvers<CommentThreadHeadsPage>();
    const landing = Promise.withResolvers<CommentThreadHeadsPage>();
    const answer = {
      ...commentsInBody,
      threads: COMMENTS.map((row) =>
        row.comment.id === REMARK.comment.id
          ? { ...row, comment: { ...row.comment, body, edited_at: null } }
          : row
      ),
    } satisfies CommentThreadPage;
    const marked: CommentThreadPage = {
      ...answer,
      threads: answer.threads.map((row) =>
        row.comment.id === REMARK.comment.id
          ? { ...row, comment: { ...row.comment, edited_at: EDITED_AT } }
          : row
      ),
    };
    const comments = spyOn(api, "listCommentThreadHeads").mockResolvedValue(
      pageWithHeads(commentsInBody as unknown as CommentThreadPage)
    );
    const save = spyOn(api, "saveCommentBody").mockResolvedValue({
      blocks: [],
      body,
      id: REMARK.comment.id,
      indexed: false,
    });
    // A record the heads page holds in part reads its thread whole as it opens; the server
    // answers the comment as it stands, with the saved body and edit mark once the save landed.
    answerRequests(
      http.get("/api/v1/comments/:id", ({ params }) => {
        if (params.id !== REMARK.comment.id) return new Response(null, { status: 404 });
        const comment =
          save.mock.calls.length === 0
            ? REMARK.comment
            : { ...REMARK.comment, body, edited_at: EDITED_AT };
        return Response.json({ comment, replies: REMARK.replies ?? [] });
      })
    );
    const client = signedInAsReader(
      new DispatchQueryClient({
        defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
      })
    );
    const drawn = drawThreads(threadsAt(REMARK.comment.id), { client });
    const key = commentThreadHeadsQuery(KEY).queryKey;
    const post = () =>
      client
        .getQueryData(key)
        ?.pages[0]?.threads?.find((row) => row.comment.id === REMARK.comment.id)?.comment;
    try {
      await waitFor(() => expect(entry(REMARK.comment.id)).toBeDefined());
      await waitFor(() => expect(client.isFetching()).toBe(0));
      const before = comments.mock.calls.length;
      comments
        .mockImplementationOnce(() => first.promise)
        .mockImplementationOnce(() => landing.promise)
        .mockResolvedValue(pageWithHeads(marked));
      await user.click(
        within(entry(REMARK.comment.id) as HTMLElement).getByRole("button", {
          name: CONTROL_LABELS.edit,
        })
      );
      const field = within(entry(REMARK.comment.id) as HTMLElement).getByRole("textbox", {
        name: "Edit comment",
      });
      await user.clear(field);
      await user.paste(body);
      await user.click(
        within(entry(REMARK.comment.id) as HTMLElement).getByRole("button", { name: "Save" })
      );
      await waitFor(() => expect(comments).toHaveBeenCalledTimes(before + 1));
      expect(save).toHaveBeenCalledTimes(1);
      const event = correction("comment", REMARK.comment.id, true, { issue_key: KEY });

      expectReadKept(client, key, { ...event, issue_key: KEY }, "alice");

      expect(comments).toHaveBeenCalledTimes(before + 1);
      expect(post()?.edited_at).toBe(EDITED_AT);

      await act(async () => first.resolve(pageWithHeads(answer)));
      await waitFor(() => expect(comments).toHaveBeenCalledTimes(before + 2));
      await waitFor(() =>
        expect(
          within(entry(REMARK.comment.id) as HTMLElement).queryByRole("textbox", {
            name: "Edit comment",
          })
        ).toBeNull()
      );
      await waitFor(() => expect(entry(REMARK.comment.id)).toHaveTextContent(body));
      expect(post()).toMatchObject({ body, edited_at: EDITED_AT });
      await act(async () => landing.resolve(pageWithHeads(marked)));
      await waitFor(() => expect(client.isFetching()).toBe(0));
      expect(comments).toHaveBeenCalledTimes(before + 2);
      expect(entry(REMARK.comment.id)).toHaveTextContent(body);
      expect(post()).toMatchObject({ body, edited_at: EDITED_AT });
    } finally {
      await act(async () => {
        first.resolve(pageWithHeads(answer));
        landing.resolve(pageWithHeads(marked));
        drawn.done();
      });
      comments.mockRestore();
      save.mockRestore();
      client.clear();
      window.restore();
    }
  });

  for (const kind of ["comment", "ask"] as const) {
    test(`a saved reply in a partial ${kind} record shows its new body before any edit event`, async () => {
      const window = stubWindow(1440);
      const ask = SETTLED;
      const original = kind === "comment" ? REMARK.replies?.[0] : ask?.thread.replies[1];
      if (ask === undefined || original === undefined) throw new Error("the thread has no reply");
      const reply = { ...original, author: REMARK.comment.author } as CommentWithTrees;
      const root = kind === "comment" ? REMARK.comment.id : ask.id;
      answerThreads(
        kind === "comment"
          ? {
              comments: () =>
                pageWithHeads({
                  ...commentsInBody,
                  threads: COMMENTS.map((row) =>
                    row.comment.id === root ? { ...row, replies: [reply] } : row
                  ),
                }),
            }
          : {
              asks: () => ({
                ...asksThreadBody,
                threads: asksThreadBody.threads.map((row) =>
                  row.id === root
                    ? { ...row, thread: { ...row.thread, replies: [replyHead(reply)] } }
                    : row
                ),
              }),
            }
      );
      const body = "The saved reply is visible before its edit event.";
      const saved = { ...reply, body, edited_at: EDITED_AT };
      const save = spyOn(api, "saveCommentBody").mockResolvedValue({
        blocks: [],
        body,
        id: reply.id,
        indexed: false,
      });
      const read = spyOn(api, "getCommentBody").mockResolvedValue({
        answer: { blocks: [], body: reply.body, id: reply.id, indexed: false },
        etag: '"0"',
      });
      let wholeReads = 0;
      answerRequests(
        http.get(`/api/v1/${kind === "comment" ? "comments" : "asks"}/:id`, ({ params }) => {
          if (params.id !== root) return new Response(null, { status: 404 });
          wholeReads += 1;
          const replies = [save.mock.calls.length === 0 ? reply : saved];
          return Response.json(
            kind === "comment"
              ? { comment: REMARK.comment, replies }
              : { ...ask.thread, ask, replies }
          );
        })
      );
      const client = signedInAsReader(
        new DispatchQueryClient({
          defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
        })
      );
      const drawn = drawThreads(threadsAt(root), { client });
      const user = userEvent.setup();
      try {
        await waitFor(() => expect(entry(reply.id)).toHaveTextContent(reply.body));
        await waitFor(() => expect(client.isFetching()).toBe(0));
        expect(wholeReads).toBe(1);
        await user.click(
          within(entry(reply.id) as HTMLElement).getByRole("button", {
            name: CONTROL_LABELS.edit,
          })
        );
        const field = within(entry(reply.id) as HTMLElement).getByRole("textbox", {
          name: "Edit comment",
        });
        await user.clear(field);
        await user.paste(body);
        await user.click(
          within(entry(reply.id) as HTMLElement).getByRole("button", { name: "Save" })
        );
        await waitFor(() =>
          expect(
            within(entry(reply.id) as HTMLElement).queryByRole("textbox", {
              name: "Edit comment",
            })
          ).toBeNull()
        );
        await waitFor(() => expect(entry(reply.id)).toHaveTextContent(body));
        // Opening, the host's save refresh, and the intentionally separate landing refresh.
        await waitFor(() => expect(wholeReads).toBe(3));
        await waitFor(() => expect(client.isFetching()).toBe(0));
        expect(save).toHaveBeenCalledTimes(1);
        expect(entry(reply.id)).toHaveTextContent(body);
      } finally {
        drawn.done();
        save.mockRestore();
        read.mockRestore();
        client.clear();
        window.restore();
      }
    });
  }

  test("a reply under an ask refreshes its pages, and an edit waits for its comments read through the viewer's edit event before refreshing asks", async () => {
    const window = stubWindow(1440);
    let askPages: unknown = asksThreadBody;
    const sent = answerThreads({ asks: () => askPages });
    const user = userEvent.setup();
    const plannerReply = SETTLED?.thread.replies[0];
    const readerReply = SETTLED?.thread.replies[1];
    if (readerReply === undefined) throw new Error("the settled ask has no reader reply");
    const comment = readerReply as unknown as CommentWithTrees;
    const first = Promise.withResolvers<CommentWithTrees[]>();
    const comments = spyOn(api, "listComments").mockResolvedValue([comment]);
    const create = spyOn(api, "createComment").mockResolvedValue({
      ...(readerReply ?? {}),
      body: "Under the ask's reply.",
      id: "ask-sub-reply",
    } as never);
    const edit = spyOn(api, "saveCommentBody").mockResolvedValue({
      blocks: [],
      body: "Thank you very much.",
      id: readerReply?.id ?? "",
      indexed: false,
    });
    // The edit reads the reply's body with its ETag as it opens, and its save is held to it.
    const read = spyOn(api, "getCommentBody").mockResolvedValue({
      answer: {
        blocks: [],
        body: readerReply?.body ?? "",
        id: readerReply?.id ?? "",
        indexed: false,
      },
      etag: '"0"',
    });
    const client = signedInAsReader(
      new DispatchQueryClient({
        defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
      })
    );
    const key = issueCommentsQuery(KEY).queryKey;
    client.setQueryData(key, [comment]);
    const observer = new QueryObserver(client, issueCommentsQuery(KEY));
    const stop = observer.subscribe(() => {});
    const drawn = drawThreads(threadsAt(SETTLED?.id), { client });
    try {
      await waitFor(() => expect(entry(plannerReply?.id ?? "")).toBeDefined());
      await waitFor(() => expect(drawn.client.isFetching()).toBe(0));
      const asksBeforeReply = sent.asks;
      await user.click(
        within(entry(plannerReply?.id ?? "") as HTMLElement).getByRole("button", {
          name: CONTROL_LABELS.reply,
        })
      );
      await user.click(replyField(plannerReply?.id ?? ""));
      await user.paste("Under the ask's reply.");
      await user.click(
        within(box(plannerReply?.id ?? "") as HTMLElement).getByRole("button", {
          name: CONTROL_LABELS.send,
        })
      );
      await waitFor(() =>
        expect(
          sent.asks,
          "replying under an ask's reply did not read the ask pages again"
        ).toBeGreaterThan(asksBeforeReply)
      );
      await waitFor(() => expect(drawn.client.isFetching()).toBe(0));
      const asksBeforeEdit = sent.asks;
      const commentsBeforeEdit = comments.mock.calls.length;
      const saved = { ...comment, body: "Thank you very much.", edited_at: EDITED_AT };
      comments.mockReturnValueOnce(first.promise).mockResolvedValue([saved]);
      askPages = {
        ...asksThreadBody,
        threads: asksThreadBody.threads.map((ask) => ({
          ...ask,
          thread: {
            ...ask.thread,
            replies: ask.thread.replies.map((reply) =>
              reply.id === saved.id ? { ...reply, body: saved.body, edited_at: EDITED_AT } : reply
            ),
          },
        })),
      };
      await user.click(
        within(entry(readerReply?.id ?? "") as HTMLElement).getByRole("button", {
          name: CONTROL_LABELS.edit,
        })
      );
      const field = within(
        entry(readerReply?.id ?? "") as HTMLElement
      ).getByRole<HTMLTextAreaElement>("textbox", { name: "Edit comment" });
      await user.clear(field);
      await user.paste(saved.body);
      await user.click(
        within(entry(readerReply?.id ?? "") as HTMLElement).getByRole("button", {
          name: "Save",
        })
      );
      await waitFor(() => expect(comments).toHaveBeenCalledTimes(commentsBeforeEdit + 1));
      expect(sent.asks).toBe(asksBeforeEdit);
      const event = correction("comment", saved.id, true, {
        ask_id: SETTLED?.id,
        issue_key: KEY,
      });

      expectReadKept(client, key, { ...event, issue_key: KEY }, "alice");

      expect(comments).toHaveBeenCalledTimes(commentsBeforeEdit + 1);
      expect(client.getQueryData(key)?.[0]?.edited_at).toBe(EDITED_AT);
      expect(sent.asks).toBe(asksBeforeEdit);
      expect(field.value).toBe(saved.body);
      await act(async () => first.resolve([{ ...saved, edited_at: null }]));
      await waitFor(() =>
        expect(
          sent.asks,
          "editing a comment inside an ask thread did not read the ask pages again"
        ).toBeGreaterThan(asksBeforeEdit)
      );
      await waitFor(() => expect(client.isFetching()).toBe(0));
      await waitFor(() => expect(entry(saved.id)).toHaveTextContent(saved.body));
      expect(client.getQueryData(key)?.[0]).toMatchObject(saved);
    } finally {
      await act(async () => {
        first.resolve([comment]);
        stop();
        drawn.done();
      });
      comments.mockRestore();
      create.mockRestore();
      edit.mockRestore();
      read.mockRestore();
      client.clear();
      window.restore();
    }
  });

  // Reply at its three places: the page offers Reply only on a
  // post a view or an earlier act read, and an opened record holds its posts whole from the
  // thread pages it was drawn from, so Reply opens its box under the entry with the post it
  // holds, a comment's and a message's alike, and sends no read. The record is today's, drawn
  // from today's thread pages: t7's pages that leave a reply's words out change how a record
  // opens, and this press stays as it is.
  test("Reply in an opened record opens its box with the post it holds and sends no read", async () => {
    const window = stubWindow(1440);
    const sent = answerThreads();
    const user = userEvent.setup();
    const [planner] = REMARK.replies ?? [];
    const root = FIRST_MESSAGE?.message;
    try {
      for (const [record, post] of [
        [REMARK.comment.id, planner?.id ?? ""],
        [root?.id ?? "", root?.id ?? ""],
      ] as const) {
        const drawn = drawThreads(threadsAt(record));
        try {
          await waitFor(() => expect(entry(post)).toBeDefined());
          await waitFor(() => expect(drawn.client.isFetching()).toBe(0));
          const before = { ...sent };
          const request = spyOn(globalThis, "fetch");
          try {
            await user.click(
              within(entry(post) as HTMLElement).getByRole("button", {
                name: CONTROL_LABELS.reply,
              })
            );
            expect(box(post), `the Reply of ${post} opened no box under it`).toBeDefined();
            expect(replyField(post)).toBeDefined();
            await act(async () => Bun.sleep(20));
            expect(request, `the Reply of ${post} sent a request`).not.toHaveBeenCalled();
            expect(sent, `the Reply of ${post} read a thread page again`).toEqual(before);
          } finally {
            request.mockRestore();
          }
        } finally {
          drawn.done();
        }
      }
    } finally {
      window.restore();
    }
  });

  // A record a page holds in part - its replies'
  // words left out under `replies=heads` - opens with its root and the busy mark, sends its
  // thread's whole read then, and draws its replies' words from that answer. The Reply under a
  // reply so read opens its box with the post it holds and sends nothing more.
  test("a record held in part reads its thread whole as it opens, and Reply then sends no read", async () => {
    const window = stubWindow(1440);
    const user = userEvent.setup();
    const [planner] = REMARK.replies ?? [];
    const post = planner?.id ?? "";
    const whole = Promise.withResolvers<void>();
    let threadReads = 0;
    const sent = answerThreads({ comments: () => pageWithHeads(commentsInBody as never) });
    answerRequests(
      http.get("/api/v1/comments/:id", async ({ params }) => {
        if (params.id !== REMARK.comment.id) return new Response(null, { status: 404 });
        threadReads += 1;
        await whole.promise;
        return Response.json({ comment: REMARK.comment, replies: REMARK.replies ?? [] });
      })
    );
    const drawn = drawThreads(threadsAt(REMARK.comment.id));
    try {
      // The record opens with its root alone, busy, and its thread is read whole then.
      await waitFor(() => expect(entry(REMARK.comment.id)).toBeDefined());
      expect(opened(), "the record held in part draws no busy mark").toHaveAttribute(
        "aria-busy",
        "true"
      );
      expect(entry(post), "a reply whose words the page left out was drawn").toBeUndefined();
      await waitFor(() => expect(threadReads, "the thread's whole read was not sent").toBe(1));
      await act(async () => whole.resolve());
      // The words arrive with that answer, and the record is busy no more.
      await waitFor(() => expect(entry(post)).toBeDefined());
      expect(entry(post)?.textContent).toContain(planner?.body ?? "");
      expect(opened()).not.toHaveAttribute("aria-busy");
      await waitFor(() => expect(drawn.client.isFetching()).toBe(0));
      const before = { ...sent };
      const request = spyOn(globalThis, "fetch");
      try {
        await user.click(
          within(entry(post) as HTMLElement).getByRole("button", { name: CONTROL_LABELS.reply })
        );
        expect(box(post), "the Reply of a reply read whole opened no box under it").toBeDefined();
        expect(replyField(post)).toBeDefined();
        await act(async () => Bun.sleep(20));
        expect(request, "the Reply sent a request").not.toHaveBeenCalled();
        expect(threadReads, "the Reply read the thread again").toBe(1);
        expect(sent, "the Reply read a thread page again").toEqual(before);
      } finally {
        request.mockRestore();
      }
    } finally {
      whole.resolve();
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
      published: publishedNames(new Map([[cited, name]])),
    });
    try {
      const words = () => entry(planner?.id ?? "")?.querySelector(".dispatch-markdown");
      await waitFor(() => expect(words()?.textContent).toBe(`Read ${name} first.`));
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
        const found = entry(SETTLED?.id ?? "")?.querySelector<HTMLElement>(
          `[data-testid="ask-${SETTLED?.id}"]`
        );
        expect(found, "the settled ask draws no record").toBeTruthy();
        return found as HTMLElement;
      });
      // The answered record is the page's pane grey inside its hairline, where `main`'s palette
      // draws the success callout (`AskCompletionCard`'s `TONES`).
      expect(record, "the settled ask draws no record of the new page").toHaveClass(
        pageHairBorder,
        pagePaneBg
      );
      expect(record, "the settled ask draws main's success callout").not.toHaveClass(
        calloutSuccessBg
      );
    } finally {
      drawn.done();
      window.restore();
    }
  });

  // The record's ask body offers Decline to answer from its split button's menu, which has no
  // button of its own on the record; the dialog it opens draws in the page's
  // palette.
  test("an open question opened in its record draws Decline to answer's dialog in the new page's palette", async () => {
    const window = stubWindow(1440);
    answerThreads();
    const user = userEvent.setup();
    const drawn = drawThreads(threadsAt(OPEN_ASK?.id));
    try {
      const more = await waitFor(() =>
        within(entry(OPEN_ASK?.id ?? "") as HTMLElement).getByRole("button", {
          name: "More actions",
        })
      );
      await user.click(more);
      await user.click(
        await within(document.body).findByRole("menuitem", { name: ASK_DECLINE_WORDS.decline })
      );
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
      // The comment on the spec's text links to no node: the base has no node anchor for it yet.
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
