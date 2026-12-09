import { afterEach, expect, spyOn, test } from "bun:test";
import type {
  AskRead,
  AskThreadRow,
  CommentRead,
  CommentThreadPage,
  CommentThreadRow,
  MessageRead,
  MessageThreadPage,
  MessageThreadRow,
} from "@legion/contracts";
import { type RenderResult, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { api, type ReplyPageQuery } from "../../../api/client";
import { issueMessagesQuery } from "../../../api/queries";
import type { Actor, CommentWithTrees, MessageWithTrees } from "../../../api/types";
import asksThreadBody from "./fixtures/asks-thread.json";
import commentsInBody from "./fixtures/comments-in.json";
import messagesInBody from "./fixtures/messages-in.json";
import { drawOpenedRecord } from "./record-test-fixture";
import { capturedRecord } from "./thread-fixtures";
import type { ThreadRecord } from "./thread-records";
import { answerThreads, ISSUE } from "./threads-view-fixture";

/**
 * The opened record of a thread of 857 replies reads them 200 at a time, newest first, as root R40
 * pages comments (dispatch://INFRA-6935, S10; the architect's ruling
 * dispatch://INFRA-6935/comment/93ab8745-d00b-4586-94f0-44693e6985f2, plan v33 step 5c), for each
 * of its three reads: a comment thread's (`GET /api/v1/comments/{id}`), a message thread's
 * (`GET /api/v1/messages/{id}`) and an ask's, which the ask card reads (`GET /api/v1/asks/{id}`).
 * 200 are read at the open and nothing earlier before a press; folded, the one control names every
 * earlier reply, "Show 855 earlier replies"; its first press shows the 198 already read and reads
 * nothing; then the control above them names the replies not read yet, and each press reads one
 * page of 200, so it names 657, 457, 257 and 57, the last press reading 57, and then none; "Show
 * fewer replies" folds them all again.
 */

const REPLIES = 857;
const PAGE = 200;

const BOB: Actor = { id: "bob", kind: "user" };
const PLANNER: Actor = {
  id: "threads-planner",
  kind: "session",
  origin: { session_title: "Planner (threads)" },
};

const COMMENT = (commentsInBody as unknown as CommentThreadPage).threads?.find((row) =>
  row.comment.body.startsWith("The list should name the daemon")
);
const MESSAGE = (messagesInBody as unknown as MessageThreadPage).threads?.find((row) =>
  row.message.body.startsWith("Can the list show")
);
const ASK = asksThreadBody.threads.find((row) => row.question.startsWith("Should Waiting on me"));

/** The time of the thread's `n`th reply, a second after the one before, after every root of the
 *  fixtures. */
function at(n: number): string {
  return new Date(Date.UTC(2026, 10, 27, 0, 0, n)).toISOString();
}

/** The id of the thread's `n`th reply. */
function idOf(n: number): string {
  return `00000000-0000-4000-8000-${String(n).padStart(12, "0")}`;
}

/** The thread's 857 replies, oldest first: `reply(n)` makes the `n`th. */
function thread<Reply>(reply: (n: number) => Reply): readonly Reply[] {
  return Array.from({ length: REPLIES }, (_, index) => reply(index + 1));
}

/** The words and the writer of the `n`th reply. */
function written(n: number) {
  return {
    author: n % 2 === 0 ? BOB : PLANNER,
    body: `Reply ${n}.`,
    created_at: at(n),
    id: idOf(n),
  };
}

/** What the reads of a record sent and were answered. */
interface Reads {
  /** The page each read asked for, in order. */
  readonly asked: (ReplyPageQuery | undefined)[];
  /** How many replies each read answered. */
  readonly answered: number[];
  /** The position each read answered for the page before its replies. */
  readonly before: (string | undefined)[];
}

/** The server's page of `replies` (oldest first) a read under `page` answers: the newest
 *  `replies_limit` before `replies_before`, how many stand before them, and the position of the
 *  page before them where any does. */
function pageOf<Reply extends { readonly id: string }>(
  replies: readonly Reply[],
  page: ReplyPageQuery | undefined,
  reads: Reads
) {
  reads.asked.push(page);
  const before = page?.replies_before;
  const end = before === undefined ? replies.length : replies.findIndex((one) => one.id === before);
  const start = Math.max(0, end - (page?.replies_limit ?? replies.length));
  const shown = replies.slice(start, end);
  const position = start > 0 ? shown[0]?.id : undefined;
  reads.answered.push(shown.length);
  reads.before.push(position);
  return {
    replies: shown,
    replies_remaining: start,
    ...(position === undefined ? {} : { replies_before: position }),
  };
}

function newReads(): Reads {
  return { answered: [], asked: [], before: [] };
}

let restore: (() => void) | undefined;

afterEach(() => {
  restore?.();
  restore = undefined;
});

/** Fails unless the record drawn in `view` reads and folds its 857 replies as the ruling says:
 *  `drawn` counts the replies it draws. */
async function expectPagedFold(view: RenderResult, reads: Reads, drawn: () => number) {
  const user = userEvent.setup();
  const control = (name: string) => view.findByRole("button", { name });
  // 200 read at the open, and nothing earlier before a press.
  await waitFor(() => expect(reads.answered).toEqual([PAGE]));
  expect(reads.asked).toEqual([{ replies_limit: PAGE }]);
  // Folded, the one control names every earlier reply, read or not.
  await user.click(await control("Show 855 earlier replies"));
  // Its first press shows the 198 replies already read, beside the newest two, and reads nothing.
  await control("Show fewer replies");
  expect(drawn()).toBe(PAGE);
  expect(reads.asked).toHaveLength(1);
  // The control above them names the replies not read yet, and each press reads one page of 200
  // from the position the page before answered.
  let shown = PAGE;
  for (const [left, page] of [
    [657, 200],
    [457, 200],
    [257, 200],
    [57, 57],
  ] as const) {
    const asked = reads.asked.length;
    await user.click(await control(`Show ${left} earlier replies`));
    shown += page;
    await waitFor(() => expect(drawn()).toBe(shown));
    expect(reads.asked).toHaveLength(asked + 1);
    expect(reads.asked.at(-1)).toEqual({
      replies_before: reads.before[asked - 1],
      replies_limit: PAGE,
    });
    expect(reads.answered.at(-1)).toBe(page);
  }
  expect(reads.answered).toEqual([200, 200, 200, 200, 57]);
  expect(shown).toBe(REPLIES);
  expect(view.queryByRole("button", { name: /^Show \d+ earlier repl/ })).toBeNull();
  // "Show fewer replies" folds them all again, and reads nothing.
  await user.click(await control("Show fewer replies"));
  await control("Show 855 earlier replies");
  expect(drawn()).toBe(2);
  expect(reads.asked).toHaveLength(5);
}

/** How many entries of the opened record but its root are drawn. */
function drawnEntries(view: RenderResult, record: ThreadRecord): () => number {
  return () =>
    [...view.container.querySelectorAll("[data-thread-entry]")].filter(
      (entry) => entry.getAttribute("data-thread-entry") !== record.root.id
    ).length;
}

/** The record a page row in its rows' form gives (S9): the newest five replies, with the
 *  thread's reply count and authors. */
function recordOf(row: AskThreadRow | CommentThreadRow | MessageThreadRow): ThreadRecord {
  const record = capturedRecord(row);
  expect(record.earlier).toBe(REPLIES - 5);
  return record;
}

test("a comment thread's record of 857 replies reads 200 at the open and each earlier page of 200 only when pressed", async () => {
  if (COMMENT === undefined) throw new Error("The comment page of the fixtures holds no remark.");
  const root = COMMENT.comment;
  const template = (COMMENT.replies ?? [])[0];
  if (template === undefined) throw new Error("The remark holds no reply.");
  const replies = thread<CommentWithTrees>((n) => ({
    ...template,
    ...written(n),
    anchor: null,
    answers: root.id,
    reply_block: null,
    reply_to: root.id,
  }));
  const reads = newReads();
  const read = spyOn(api, "getComment").mockImplementation(async (id, page) => {
    expect(id).toBe(root.id);
    return { comment: root, ...pageOf(replies, page, reads) } as CommentRead;
  });
  restore = () => read.mockRestore();
  answerThreads();
  const record = recordOf({
    authors: [root.author, PLANNER, BOB],
    comment: root,
    last_activity_at: at(REPLIES),
    replies: replies.slice(-5),
    reply_count: REPLIES,
  });
  const view = drawOpenedRecord(record);
  try {
    await expectPagedFold(view, reads, drawnEntries(view, record));
  } finally {
    view.unmount();
  }
}, 180_000);

test("a message thread's record of 857 replies reads 200 at the open and each earlier page of 200 only when pressed", async () => {
  if (MESSAGE === undefined) throw new Error("The message page of the fixtures holds no message.");
  const root = MESSAGE.message;
  const template = (MESSAGE.replies ?? [])[0];
  if (template === undefined) throw new Error("The message holds no reply.");
  // Reply 500 is on the first earlier page; its parent is on the last.
  const replies = thread<MessageWithTrees>((n) => ({
    ...template,
    ...written(n),
    in_reply_to: n === 500 ? idOf(1) : root.id,
    reply_block: null,
  }));
  const reads = newReads();
  const read = spyOn(api, "getMessageThread").mockImplementation(async (id, page) => {
    expect(id).toBe(root.id);
    const held = pageOf(replies, page, reads);
    return {
      message: root,
      ...held,
      reply_parents: held.replies.some((reply) => reply.id === idOf(500))
        ? { [idOf(1)]: PLANNER }
        : {},
    } as MessageRead;
  });
  restore = () => read.mockRestore();
  answerThreads();
  const record = recordOf({
    authors: [root.author, PLANNER, BOB],
    last_activity_at: at(REPLIES),
    message: root,
    replies: replies.slice(-5),
    reply_count: REPLIES,
  });
  const view = drawOpenedRecord(record);
  try {
    const drawn = drawnEntries(view, record);
    await expectPagedFold(view, reads, () => {
      const count = drawn();
      if (count === PAGE * 2) {
        // Neither loaded page nor a cached conversation can supply this parent's author.
        expect(
          view.container.querySelector(`[data-thread-entry="${idOf(500)}"] [data-thread-parent]`)
        ).toHaveTextContent("in reply to Planner (threads)");
        expect(view.container.querySelector(`[data-thread-entry="${idOf(1)}"]`)).toBeNull();
        expect(view.client.getQueryData(issueMessagesQuery(ISSUE.key).queryKey)).toBeUndefined();
      }
      return count;
    });
  } finally {
    view.unmount();
  }
}, 180_000);

test("an ask's record of 857 replies has its card read 200 at the open and each earlier page of 200 only when pressed", async () => {
  if (ASK === undefined) throw new Error("The ask page of the fixtures holds no open question.");
  const template = ASK.thread.replies[0];
  if (template === undefined) throw new Error("The open question holds no reply.");
  const replies = thread<CommentWithTrees>(
    (n) => ({ ...template, ...written(n) }) as CommentWithTrees
  );
  const reads = newReads();
  const read = spyOn(api, "getAsk").mockImplementation(async (id, page) => {
    expect(id).toBe(ASK.id);
    return { ask: ASK, ...ASK.thread, ...pageOf(replies, page, reads) } as unknown as AskRead;
  });
  restore = () => read.mockRestore();
  answerThreads();
  const record = recordOf({
    ...ASK,
    authors: [ASK.author as Actor, PLANNER, BOB],
    reply_count: REPLIES,
    thread: { ...ASK.thread, replies: replies.slice(-5) },
  } as unknown as AskThreadRow);
  const view = drawOpenedRecord(record);
  try {
    await expectPagedFold(
      view,
      reads,
      () => view.container.querySelectorAll("[data-ask-card] [data-reply]").length
    );
  } finally {
    view.unmount();
  }
}, 180_000);
