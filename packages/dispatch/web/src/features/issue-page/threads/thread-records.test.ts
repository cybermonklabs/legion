import { expect, test } from "bun:test";
import type {
  AskThreadPage,
  AskThreadRow,
  CommentThreadPage,
  CommentThreadRow,
  MessageThreadPage,
  MessageThreadRow,
} from "@legion/contracts";

import type { AskRead, CommentRead } from "../../../api/types";
import { compareTimestamps } from "../../../lib/timestamps";
import askBody from "./fixtures/ask.json";
import asksThreadBody from "./fixtures/asks-thread.json";
import commentReplyToBody from "./fixtures/comment-reply-to.json";
import commentsInBody from "./fixtures/comments-in.json";
import commentsInBeforeBody from "./fixtures/comments-in-before.json";
import messagesInBody from "./fixtures/messages-in.json";
import messagesNoneBody from "./fixtures/messages-none.json";
import { nodeLink, type ThreadRecord, threadRecords } from "./thread-records";

// The pages the server answered at the head the fixtures' README names (fixtures/README.md).
const COMMENT_ROWS = [
  ...((commentsInBody as unknown as CommentThreadPage).threads ?? []),
  ...((commentsInBeforeBody as unknown as CommentThreadPage).threads ?? []),
];
const MESSAGE_ROWS = [
  ...((messagesInBody as unknown as MessageThreadPage).threads ?? []),
  ...((messagesNoneBody as unknown as MessageThreadPage).threads ?? []),
];
const ASK_ROWS = (asksThreadBody as unknown as AskThreadPage).threads ?? [];

function commentRow(prefix: string): CommentThreadRow {
  const row = COMMENT_ROWS.find((one) => one.comment.id.startsWith(prefix));
  if (row === undefined) throw new Error(`No comment page of the fixtures holds ${prefix}.`);
  return row;
}

function messageRow(prefix: string): MessageThreadRow {
  const row = MESSAGE_ROWS.find((one) => one.message.id.startsWith(prefix));
  if (row === undefined) throw new Error(`No message page of the fixtures holds ${prefix}.`);
  return row;
}

function askRow(prefix: string): AskThreadRow {
  const row = ASK_ROWS.find((one) => one.id.startsWith(prefix));
  if (row === undefined) throw new Error(`No ask page of the fixtures holds ${prefix}.`);
  return row;
}

/** Each record's id, with the ids of its replies, each cut to its first eight characters. */
function shape(records: readonly ThreadRecord[]) {
  return records.map((record) => ({
    id: record.id.slice(0, 8),
    replies: record.replies.map((reply) => reply.id.slice(0, 8)),
  }));
}

test("a reply with a quote on a post begins a record of its own, on text, in the post's thread", () => {
  const [quoting, post] = threadRecords(commentRow("9bffbaf4"));
  expect(quoting?.id.slice(0, 8)).toBe("b76c1500");
  expect(quoting?.onText).toBe(true);
  expect(quoting?.quote).toBe("twenty threads");
  expect(post?.id.slice(0, 8)).toBe("9bffbaf4");
  expect(post?.onText).toBe(false);
  expect(quoting?.thread).toBe(post?.thread ?? "");
  expect(quoting?.thread.slice(0, 8)).toBe("9bffbaf4");
});

test("the comment that answers a quoting reply is in the quoting reply's record and not in the post's", () => {
  expect(shape(threadRecords(commentRow("9bffbaf4")))).toEqual([
    { id: "b76c1500", replies: ["60c658ae"] },
    { id: "9bffbaf4", replies: ["80aae665"] },
  ]);
});

test("each record of a thread that holds two draws its own last activity, the newest record first", () => {
  const [quoting, post] = threadRecords(commentRow("9bffbaf4"));
  // The reviewer's answer to the quoting reply is the thread's last write, and the colleague's
  // reply is the post's.
  expect(quoting?.lastActivity).toBe(commentRow("9bffbaf4").last_activity_at);
  expect(post?.lastActivity).toBe(post?.replies[0]?.created_at ?? "");
});

test("a reply with a quote to a record on text already joins that record", () => {
  const records = threadRecords(commentRow("173f824f"));
  expect(shape(records)).toEqual([{ id: "173f824f", replies: ["ccf20579", "8ccd6896"] }]);
  expect(records[0]?.onText).toBe(true);
  expect(records[0]?.quote).toBe(commentRow("173f824f").comment.anchor?.quote);
});

test("a reply with a quote to a record that a quoting reply began joins that record", () => {
  // A copy of the post's thread whose reviewer's answer to the planner's quoting reply quotes a
  // block of it, with the planner's own reply block.
  const row = commentRow("9bffbaf4");
  const block = row.replies?.find((reply) => reply.id.startsWith("b76c1500"))?.reply_block;
  const quotes = {
    ...row,
    replies: (row.replies ?? []).map((reply) =>
      reply.id.startsWith("60c658ae") ? { ...reply, reply_block: block ?? null } : reply
    ),
  };
  expect(shape(threadRecords(quotes))).toEqual([
    { id: "b76c1500", replies: ["60c658ae"] },
    { id: "9bffbaf4", replies: ["80aae665"] },
  ]);
});

test("answers in a chain stand in one record of a message thread, at every depth", () => {
  const records = threadRecords(messageRow("79f8934f"));
  expect(shape(records)).toEqual([
    { id: "79f8934f", replies: ["89e9613e", "641e7b91", "75ff654e", "16076f33"] },
  ]);
});

test("answers in a chain that leads to a quoting reply stand in that reply's record", () => {
  // A copy of the thread whose planner's first reply quotes a block of the reader's message,
  // with the tester's reply block of the other thread: the reader's answer to it and the
  // planner's two answers to the reader lead to it.
  const row = messageRow("79f8934f");
  const block = messageRow("633e68bb").replies?.[0]?.reply_block ?? null;
  const quoted = {
    ...row,
    replies: (row.replies ?? []).map((reply) =>
      reply.id.startsWith("89e9613e") ? { ...reply, reply_block: block } : reply
    ),
  };
  expect(shape(threadRecords(quoted))).toEqual([
    { id: "89e9613e", replies: ["641e7b91", "75ff654e", "16076f33"] },
    { id: "79f8934f", replies: [] },
  ]);
});

test("a message thread is one record of its root and every message under it", () => {
  const row = messageRow("79f8934f");
  const [only] = threadRecords(row);
  expect(only?.kind).toBe("message");
  expect(only?.thread).toBe(row.message.id);
  expect(only?.lastActivity).toBe(row.last_activity_at);
  expect(only?.writes.map((write) => write.id)).toEqual([
    row.message.id,
    ...(row.replies ?? []).map((reply) => reply.id),
  ]);
});

test("a message reply with a quote begins a record of its own in its root's thread", () => {
  const row = messageRow("633e68bb");
  const records = threadRecords(row);
  expect(shape(records)).toEqual([
    { id: "c09d23a1", replies: [] },
    { id: "633e68bb", replies: [] },
  ]);
  const [quoting, root] = records;
  expect(quoting?.kind).toBe("message");
  expect(quoting?.onText).toBe(true);
  expect(quoting?.quote).toBe("cut at a word");
  expect(quoting?.thread).toBe(row.message.id);
  expect(root?.lastActivity).toBe(row.message.created_at);
});

test("a deleted entry stays in its record, and its time counts toward the record's last activity", () => {
  const row = commentRow("dcedf166");
  const deleted = (row.replies ?? []).find((reply) => reply.deleted_at !== null);
  expect(deleted).toBeDefined();
  const [record] = threadRecords(row);
  expect(record?.replies.map((reply) => reply.id)).toContain(deleted?.id ?? "");
  // The same instant: the server writes `last_activity_at` with six fraction digits, and a
  // comment's `created_at` with its trailing zeros cut.
  expect(compareTimestamps(record?.lastActivity ?? "", deleted?.created_at ?? "")).toBe(0);
  // Read as one thread by its id, which carries no `last_activity_at`, the record finds the same
  // time from its own writes.
  const { last_activity_at: _, ...read } = row;
  expect(threadRecords(read)[0]?.lastActivity).toBe(deleted?.created_at ?? "");
});

test("an ask's record is the ask, its comments and its answer, each a write in time order", () => {
  const row = askRow("e9f454f3");
  const [record] = threadRecords(row);
  expect(record?.kind).toBe("ask");
  expect(record?.thread).toBe(row.id);
  expect(record?.lastActivity).toBe(row.last_activity_at);
  expect(record?.replies.map((reply) => reply.id.slice(0, 8))).toEqual(["0042b221", "1b5d456f"]);
  expect(record?.writes.map((write) => [write.id.slice(0, 8), write.author.id])).toEqual([
    ["e9f454f3", "threads-planner"],
    ["e9f454f3", "alice"],
    ["0042b221", "threads-planner"],
    ["1b5d456f", "alice"],
  ]);
  expect(record?.waitsOn).toBeUndefined();
});

test("each record of an open ask's thread names the person the ask waits on", () => {
  expect(threadRecords(askRow("d182c520"))[0]?.waitsOn).toBe("alice");
});

test("the read of one ask by its id gives the record its page row gives", () => {
  const fromRead = threadRecords(askBody as unknown as AskRead);
  const fromPage = threadRecords(askRow("d182c520"));
  expect(shape(fromRead)).toEqual(shape(fromPage));
  expect(fromRead[0]?.writes).toEqual(fromPage[0]?.writes ?? []);
  expect(fromRead[0]?.lastActivity).toBe(fromPage[0]?.lastActivity ?? "");
});

test("the read of a post by its id gives the records its page row gives", () => {
  const fromRead = threadRecords(commentReplyToBody as unknown as CommentRead);
  expect(shape(fromRead)).toEqual(shape(threadRecords(commentRow("9bffbaf4"))));
});

test("the people who wrote in a thread are those the server keeps a read mark for, the same on each of its records", () => {
  // The server's triggers keep a mark for a person alone: the agents who replied hold none.
  const [quoting, post] = threadRecords(commentRow("9bffbaf4"));
  const writers = (record: ThreadRecord | undefined) =>
    record?.threadWriters.map((actor) => actor.id) ?? [];
  expect(writers(quoting)).toEqual(["alice", "bob"]);
  expect(writers(post)).toEqual(writers(quoting));
  // The planner asked, and the reader replied and answered: an answer is a write in the thread.
  expect(writers(threadRecords(askRow("e9f454f3"))[0])).toEqual(["alice"]);
  // The colleague began the thread the reader replied in.
  expect(writers(threadRecords(messageRow("a10ec743"))[0])).toEqual(["bob", "alice"]);
});

test("no entry of any page is in two records, and every entry is in one", () => {
  const sources = [...COMMENT_ROWS, ...MESSAGE_ROWS, ...ASK_ROWS];
  for (const source of sources) {
    const records = threadRecords(source);
    const held = records.flatMap((record) => [
      ...(record.kind === "ask" ? [] : [record.root.id]),
      ...record.replies.map((reply) => reply.id),
    ]);
    const entries =
      "comment" in source
        ? [source.comment.id, ...(source.replies ?? []).map((reply) => reply.id)]
        : "message" in source
          ? [source.message.id, ...(source.replies ?? []).map((reply) => reply.id)]
          : (source.thread?.replies ?? []).map((reply) => reply.id);
    expect([...held].sort()).toEqual([...entries].sort());
  }
});

// R8: a record on text draws a link to its node, where a view draws that node.

/** The issue the fixtures were read from (`fixtures/README.md`). */
const KEY = "PC361E948-1";

/** The record of `records` whose id begins with `prefix`. */
function recordOf(records: readonly ThreadRecord[], prefix: string): ThreadRecord {
  const record = records.find((one) => one.id.startsWith(prefix));
  if (record === undefined) throw new Error(`No record's id begins with ${prefix}.`);
  return record;
}

/** The block the planner's reply quotes of the post (`9bffbaf4`), for a copy of another thread
 *  whose reply quotes a block. */
const QUOTED_BLOCK =
  commentRow("9bffbaf4").replies?.find((reply) => reply.id.startsWith("b76c1500"))?.reply_block ??
  null;

test("a record that a reply with a quote begins links to the post that reply answers, in Conversation", () => {
  const post = commentRow("9bffbaf4");
  const quoting = recordOf(threadRecords(post), "b76c1500");
  expect(quoting.node).toEqual({ id: post.comment.id, kind: "comment" });
  expect(nodeLink(quoting, KEY)).toBe(`/issues/${KEY}/comments/${post.comment.id}`);
  const message = messageRow("633e68bb");
  const quotingMessage = recordOf(threadRecords(message), "c09d23a1");
  expect(quotingMessage.node).toEqual({ id: message.message.id, kind: "message" });
  expect(nodeLink(quotingMessage, KEY)).toBe(`/issues/${KEY}/messages/${message.message.id}`);
  // The post's own record and the message's are on no text, so neither links to a node.
  for (const root of [
    recordOf(threadRecords(post), "9bffbaf4"),
    recordOf(threadRecords(message), "633e68bb"),
  ]) {
    expect(root.node, `${root.id} is on a node`).toBeUndefined();
    expect(nodeLink(root, KEY), `${root.id} links to a node`).toBeUndefined();
  }
});

test("a quoting reply's record links to the entry the reply answers, and to no node where the thread holds no such entry", () => {
  const row = commentRow("9bffbaf4");
  const colleague = (row.replies ?? []).find((reply) => reply.id.startsWith("80aae665"));
  if (colleague === undefined) throw new Error("The post's thread holds no colleague's reply.");
  const answering = (answers: string) => ({
    ...row,
    replies: (row.replies ?? []).map((reply) =>
      reply.id.startsWith("b76c1500") ? { ...reply, answers } : reply
    ),
  });
  expect(recordOf(threadRecords(answering(colleague.id)), "b76c1500").node).toEqual({
    id: colleague.id,
    kind: "comment",
  });
  expect(recordOf(threadRecords(answering("no-such-comment")), "b76c1500").node).toBeUndefined();
});

test("a quoting reply's record in a thread no person wrote in links to no node, since Conversation draws none of it", () => {
  const comments = commentRow("9bffbaf4");
  const planner = (comments.replies ?? []).find((reply) => reply.id.startsWith("b76c1500"))?.author;
  if (planner === undefined) throw new Error("The post's thread holds no planner's reply.");
  const agentsComments = {
    ...comments,
    comment: { ...comments.comment, author: planner },
    replies: (comments.replies ?? []).map((reply) => ({ ...reply, author: planner })),
  };
  expect(recordOf(threadRecords(agentsComments), "b76c1500").node).toBeUndefined();
  const messages = messageRow("633e68bb");
  const agentsMessages = { ...messages, message: { ...messages.message, author: planner } };
  expect(recordOf(threadRecords(agentsMessages), "c09d23a1").node).toBeUndefined();
});

test("under a question a quoting reply's record links to the entry it answers, and under an approval request only to a comment of a thread a person wrote in", () => {
  const row = askRow("d182c520");
  const thread = row.thread;
  const [reader, planner] = thread?.replies ?? [];
  if (thread === undefined || thread === null || reader === undefined || planner === undefined) {
    throw new Error("The open question holds no two replies.");
  }
  // A copy of the question whose planner's reply quotes a block of the entry it answers.
  const quoting = (answers: string | null, kind = row.kind) =>
    threadRecords({
      ...row,
      kind,
      thread: {
        ...thread,
        replies: [reader, { ...planner, answers, reply_block: QUOTED_BLOCK }],
      },
    });
  expect(recordOf(quoting(reader.id), planner.id.slice(0, 8)).node).toEqual({
    id: reader.id,
    kind: "comment",
  });
  const onAsk = recordOf(quoting(null), planner.id.slice(0, 8));
  expect(onAsk.node).toEqual({ id: row.id, kind: "ask" });
  expect(nodeLink(onAsk, KEY)).toBe(`/issues/${KEY}/asks/${row.id}`);
  // The outline draws no approval request, and draws the comments under one where a person
  // wrote among them: the reader did.
  expect(recordOf(quoting(null, "approval"), planner.id.slice(0, 8)).node).toBeUndefined();
  expect(recordOf(quoting(reader.id, "approval"), planner.id.slice(0, 8)).node).toEqual({
    id: reader.id,
    kind: "comment",
  });
});
