import { expect, test } from "bun:test";

import type {
  AskThreadPage,
  AskThreadWithThread,
  AskWithThread,
  CommentReadV2,
  CommentThreadPage,
  CommentThreadV2,
  MessageThreadItemV2,
  MessageThreadPage,
} from "../../../api/types";
import { compareTimestamps } from "../../../lib/timestamps";
import askBody from "./fixtures/ask.json";
import asksThreadBody from "./fixtures/asks-thread.json";
import commentReplyToBody from "./fixtures/comment-reply-to.json";
import commentsInBody from "./fixtures/comments-in.json";
import commentsInBeforeBody from "./fixtures/comments-in-before.json";
import messagesInBody from "./fixtures/messages-in.json";
import messagesNoneBody from "./fixtures/messages-none.json";
import { nodeLink, type ThreadRecord, threadRecords } from "./thread-records";

// The pages the server answered at the stack base (fixtures/README.md).
const COMMENT_ROWS = [
  ...((commentsInBody as unknown as CommentThreadPage).items ?? []),
  ...((commentsInBeforeBody as unknown as CommentThreadPage).items ?? []),
];
const MESSAGE_ROWS = [
  ...((messagesInBody as unknown as MessageThreadPage).items ?? []),
  ...((messagesNoneBody as unknown as MessageThreadPage).items ?? []),
];
const ASK_ROWS = (asksThreadBody as unknown as AskThreadPage).items ?? [];

function commentRow(prefix: string): CommentThreadV2 {
  const row = COMMENT_ROWS.find((one) => one.id.startsWith(prefix));
  if (row === undefined) throw new Error(`No comment page of the fixtures holds ${prefix}.`);
  return row;
}

function messageRow(prefix: string): MessageThreadItemV2 {
  const row = MESSAGE_ROWS.find((one) => one.id.startsWith(prefix));
  if (row === undefined) throw new Error(`No message page of the fixtures holds ${prefix}.`);
  return row;
}

function askRow(prefix: string): AskThreadWithThread {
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
  const [quoting, post] = threadRecords(commentRow("e16887a3"));
  expect(quoting?.id.slice(0, 8)).toBe("94b4981a");
  expect(quoting?.onText).toBe(true);
  expect(quoting?.quote).toBe("twenty threads");
  expect(post?.id.slice(0, 8)).toBe("e16887a3");
  expect(post?.onText).toBe(false);
  expect(quoting?.thread).toBe(post?.thread ?? "");
  expect(quoting?.thread.slice(0, 8)).toBe("e16887a3");
});

test("the comment that answers a quoting reply is in the quoting reply's record and not in the post's", () => {
  expect(shape(threadRecords(commentRow("e16887a3")))).toEqual([
    { id: "94b4981a", replies: ["3bc324c8"] },
    { id: "e16887a3", replies: ["1ebfc907"] },
  ]);
});

test("each record of a thread that holds two draws its own last activity, the newest record first", () => {
  const [quoting, post] = threadRecords(commentRow("e16887a3"));
  // The reviewer's answer to the quoting reply is the thread's last write, and the colleague's
  // reply is the post's.
  expect(quoting?.lastActivity).toBe(commentRow("e16887a3").last_activity_at);
  expect(post?.lastActivity).toBe(post?.replies[0]?.created_at ?? "");
});

test("a reply with a quote to a record on text already joins that record", () => {
  const records = threadRecords(commentRow("5d7c54dd"));
  expect(shape(records)).toEqual([{ id: "5d7c54dd", replies: ["926d9eb4", "9afa1580"] }]);
  expect(records[0]?.onText).toBe(true);
  expect(records[0]?.quote).toBe(commentRow("5d7c54dd").anchor?.quote);
});

test("a reply with a quote to a record that a quoting reply began joins that record", () => {
  // A copy of the post's thread whose reviewer's answer to the planner's quoting reply quotes a
  // block of it, with the planner's own reply block.
  const row = commentRow("e16887a3");
  const block = row.replies?.find((reply) => reply.id.startsWith("94b4981a"))?.reply_block;
  const quotes = {
    ...row,
    replies: (row.replies ?? []).map((reply) =>
      reply.id.startsWith("3bc324c8") ? { ...reply, reply_block: block ?? null } : reply
    ),
  };
  expect(shape(threadRecords(quotes))).toEqual([
    { id: "94b4981a", replies: ["3bc324c8"] },
    { id: "e16887a3", replies: ["1ebfc907"] },
  ]);
});

test("answers in a chain stand in one record of a message thread, at every depth", () => {
  const records = threadRecords(messageRow("ded250ff"));
  expect(shape(records)).toEqual([
    { id: "ded250ff", replies: ["2ef4aed7", "3c08834e", "f5c6c82e", "a64dccd8"] },
  ]);
});

test("answers in a chain that leads to a quoting reply stand in that reply's record", () => {
  // A copy of the thread whose planner's first reply quotes a block of the reader's message,
  // with the tester's reply block of the other thread: the reader's answer to it and the
  // planner's two answers to the reader lead to it.
  const row = messageRow("ded250ff");
  const block = messageRow("4debe278").replies?.[0]?.reply_block ?? null;
  const quoted = {
    ...row,
    replies: (row.replies ?? []).map((reply) =>
      reply.id.startsWith("2ef4aed7") ? { ...reply, reply_block: block } : reply
    ),
  };
  expect(shape(threadRecords(quoted))).toEqual([
    { id: "2ef4aed7", replies: ["3c08834e", "f5c6c82e", "a64dccd8"] },
    { id: "ded250ff", replies: [] },
  ]);
});

test("a message thread is one record of its root and every message under it", () => {
  const row = messageRow("ded250ff");
  const [only] = threadRecords(row);
  expect(only?.kind).toBe("message");
  expect(only?.thread).toBe(row.id);
  expect(only?.lastActivity).toBe(row.last_activity_at);
  expect(only?.writes.map((write) => write.id)).toEqual([
    row.id,
    ...(row.replies ?? []).map((reply) => reply.id),
  ]);
});

test("a message reply with a quote begins a record of its own in its root's thread", () => {
  const row = messageRow("4debe278");
  const records = threadRecords(row);
  expect(shape(records)).toEqual([
    { id: "d391f0f2", replies: [] },
    { id: "4debe278", replies: [] },
  ]);
  const [quoting, root] = records;
  expect(quoting?.kind).toBe("message");
  expect(quoting?.onText).toBe(true);
  expect(quoting?.quote).toBe("cut at a word");
  expect(quoting?.thread).toBe(row.id);
  expect(root?.lastActivity).toBe(row.created_at);
});

test("a deleted entry stays in its record, and its time counts toward the record's last activity", () => {
  const row = commentRow("6e85643b");
  const deleted = (row.replies ?? []).find((reply) => reply.deleted_at !== null);
  expect(deleted).toBeDefined();
  const [record] = threadRecords(row);
  expect(record?.replies.map((reply) => reply.id)).toContain(deleted?.id ?? "");
  expect(record?.lastActivity).toBe(deleted?.created_at ?? "");
  // Read as one thread by its id (`getComment`: the comment's own members, beside its replies),
  // which carries no `last_activity_at`, the record finds the same time from its own writes.
  const { last_activity_at: _activity, with_person: _person, ...read }: CommentThreadV2 = row;
  expect(threadRecords(read as CommentReadV2)[0]?.lastActivity).toBe(deleted?.created_at ?? "");
});

test("an ask's record is the ask, its comments and its answer, each a write in time order", () => {
  const row = askRow("514264e2");
  const [record] = threadRecords(row);
  expect(record?.kind).toBe("ask");
  expect(record?.thread).toBe(row.id);
  expect(record?.lastActivity).toBe(row.last_activity_at);
  expect(record?.replies.map((reply) => reply.id.slice(0, 8))).toEqual(["db781680", "6cd88e00"]);
  expect(record?.writes.map((write) => [write.id.slice(0, 8), write.author.id])).toEqual([
    ["514264e2", "threads-planner"],
    ["514264e2", "alice"],
    ["db781680", "threads-planner"],
    ["6cd88e00", "alice"],
  ]);
  expect(record?.waitsOn).toBeUndefined();
});

test("each record of an open ask's thread names the person the ask waits on", () => {
  expect(threadRecords(askRow("6e895e6e"))[0]?.waitsOn).toBe("alice");
});

test("the read of one ask by its id gives the record its page row gives", () => {
  const fromRead = threadRecords(askBody as unknown as AskWithThread);
  const fromPage = threadRecords(askRow("6e895e6e"));
  expect(shape(fromRead)).toEqual(shape(fromPage));
  expect(fromRead[0]?.writes).toEqual(fromPage[0]?.writes ?? []);
  // The page writes `last_activity_at` in UTC with six fractional digits, and an entry's own time
  // is written as the store holds it, with trailing zeros trimmed: one instant, two spellings.
  expect(compareTimestamps(fromRead[0]?.lastActivity ?? "", fromPage[0]?.lastActivity ?? "")).toBe(
    0
  );
});

test("the read of a post by its id gives the records its page row gives", () => {
  const fromRead = threadRecords(commentReplyToBody as unknown as CommentReadV2);
  expect(shape(fromRead)).toEqual(shape(threadRecords(commentRow("e16887a3"))));
});

test("the people who wrote in a thread are those the server keeps a read mark for, the same on each of its records", () => {
  // The server's triggers keep a mark for a person alone: the agents who replied hold none.
  const [quoting, post] = threadRecords(commentRow("e16887a3"));
  const writers = (record: ThreadRecord | undefined) =>
    record?.threadWriters.map((actor) => actor.id) ?? [];
  expect(writers(quoting)).toEqual(["alice", "bob"]);
  expect(writers(post)).toEqual(writers(quoting));
  // The planner asked, and the reader replied and answered: an answer is a write in the thread.
  expect(writers(threadRecords(askRow("514264e2"))[0])).toEqual(["alice"]);
  // The colleague began the thread the reader replied in.
  expect(writers(threadRecords(messageRow("4e4d9109"))[0])).toEqual(["bob", "alice"]);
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
      "question" in source
        ? (source.thread?.replies ?? []).map((reply) => reply.id)
        : [source.id, ...(source.replies ?? []).map((reply) => reply.id)];
    expect([...held].sort()).toEqual([...entries].sort());
  }
});

// R8: a record on text draws a link to its node, where a view draws that node.

/** The issue the fixtures were read from (`fixtures/README.md`). */
const KEY = "P45649706-1";

/** The record of `records` whose id begins with `prefix`. */
function recordOf(records: readonly ThreadRecord[], prefix: string): ThreadRecord {
  const record = records.find((one) => one.id.startsWith(prefix));
  if (record === undefined) throw new Error(`No record's id begins with ${prefix}.`);
  return record;
}

/** The block the planner's reply quotes of the post (`e16887a3`), for a copy of another thread
 *  whose reply quotes a block. */
const QUOTED_BLOCK =
  commentRow("e16887a3").replies?.find((reply) => reply.id.startsWith("94b4981a"))?.reply_block ??
  null;

test("a record that a reply with a quote begins links to the post that reply answers, in Conversation", () => {
  const post = commentRow("e16887a3");
  const quoting = recordOf(threadRecords(post), "94b4981a");
  expect(quoting.node).toEqual({ id: post.id, kind: "comment" });
  expect(nodeLink(quoting, KEY)).toBe(`/issues/${KEY}/comments/${post.id}`);
  const message = messageRow("4debe278");
  const quotingMessage = recordOf(threadRecords(message), "d391f0f2");
  expect(quotingMessage.node).toEqual({ id: message.id, kind: "message" });
  expect(nodeLink(quotingMessage, KEY)).toBe(`/issues/${KEY}/messages/${message.id}`);
  // The post's own record and the message's are on no text, so neither links to a node.
  for (const root of [
    recordOf(threadRecords(post), "e16887a3"),
    recordOf(threadRecords(message), "4debe278"),
  ]) {
    expect(root.node, `${root.id} is on a node`).toBeUndefined();
    expect(nodeLink(root, KEY), `${root.id} links to a node`).toBeUndefined();
  }
});

test("a quoting reply's record links to the entry the reply answers, and to no node where the thread holds no such entry", () => {
  const row = commentRow("e16887a3");
  const colleague = (row.replies ?? []).find((reply) => reply.id.startsWith("1ebfc907"));
  if (colleague === undefined) throw new Error("The post's thread holds no colleague's reply.");
  const answering = (answers: string) => ({
    ...row,
    replies: (row.replies ?? []).map((reply) =>
      reply.id.startsWith("94b4981a") ? { ...reply, answers } : reply
    ),
  });
  expect(recordOf(threadRecords(answering(colleague.id)), "94b4981a").node).toEqual({
    id: colleague.id,
    kind: "comment",
  });
  expect(recordOf(threadRecords(answering("no-such-comment")), "94b4981a").node).toBeUndefined();
});

test("a quoting reply's record in a thread no person wrote in links to no node, since Conversation draws none of it", () => {
  const comments = commentRow("e16887a3");
  const planner = (comments.replies ?? []).find((reply) => reply.id.startsWith("94b4981a"))?.author;
  if (planner === undefined) throw new Error("The post's thread holds no planner's reply.");
  const agentsComments = {
    ...comments,
    author: planner,
    replies: (comments.replies ?? []).map((reply) => ({ ...reply, author: planner })),
  };
  expect(recordOf(threadRecords(agentsComments), "94b4981a").node).toBeUndefined();
  const messages = messageRow("4debe278");
  const agentsMessages = { ...messages, author: planner };
  expect(recordOf(threadRecords(agentsMessages), "d391f0f2").node).toBeUndefined();
});

test("under a question a quoting reply's record links to the entry it answers, and under an approval request only to a comment of a thread a person wrote in", () => {
  const row = askRow("6e895e6e");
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
