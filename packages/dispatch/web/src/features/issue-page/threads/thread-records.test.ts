import { expect, test } from "bun:test";
import type {
  AskThreadPage,
  AskThreadRow,
  CommentThreadPage,
  CommentThreadRow,
  MessageThreadPage,
} from "@legion/contracts";

import { movedThreadPage, withQuotedPostDeleted } from "../../../__tests__/comment-fixture";

import type { AskRead, CommentRead } from "../../../api/types";
import askBody from "./fixtures/ask.json";
import asksThreadBody from "./fixtures/asks-thread.json";
import commentReplyToBody from "./fixtures/comment-reply-to.json";
import commentsInBody from "./fixtures/comments-in.json";
import commentsInBeforeBody from "./fixtures/comments-in-before.json";
import messagesInBody from "./fixtures/messages-in.json";
import messagesNoneBody from "./fixtures/messages-none.json";
import { nodeLink, type ThreadRecord, threadRecords } from "./thread-records";

const COMMENT_ROWS = [
  ...((commentsInBody as unknown as CommentThreadPage).threads ?? []),
  ...((commentsInBeforeBody as unknown as CommentThreadPage).threads ?? []),
];
const MOVED_ROWS = [
  ...(movedThreadPage(messagesInBody as unknown as MessageThreadPage).threads ?? []),
  ...(movedThreadPage(messagesNoneBody as unknown as MessageThreadPage).threads ?? []),
];
const ASK_ROWS = (asksThreadBody as unknown as AskThreadPage).threads ?? [];

function commentRow(prefix: string): CommentThreadRow {
  const row = COMMENT_ROWS.find((one) => one.comment.id.startsWith(prefix));
  if (row === undefined) throw new Error(`No comment page of the fixtures holds ${prefix}.`);
  return row;
}

function movedRow(prefix: string): CommentThreadRow {
  const row = MOVED_ROWS.find((one) => one.comment.id.startsWith(prefix));
  if (row === undefined) throw new Error(`No message page of the fixtures holds ${prefix}.`);
  return row;
}

function askRow(prefix: string): AskThreadRow {
  const row = ASK_ROWS.find((one) => one.id.startsWith(prefix));
  if (row === undefined) throw new Error(`No ask page of the fixtures holds ${prefix}.`);
  return row;
}

function shape(records: readonly ThreadRecord[]) {
  return records.map((record) => ({
    id: record.id.slice(0, 8),
    replies: record.replies.map((reply) => reply.id.slice(0, 8)),
  }));
}

test.each([
  ["with a quote on a post", "twenty threads"],
  ["with a quote on a post that was deleted", undefined],
])("a reply %s begins a record of its own, on text, in the post's thread", (_, quote) => {
  const row = commentRow("18ddeb81");
  const [quoting, post] = threadRecords({
    ...row,
    replies: (row.replies ?? []).map((reply) =>
      quote === undefined && reply.id.startsWith("b6099daa") ? withQuotedPostDeleted(reply) : reply
    ),
  });
  expect(quoting?.id.slice(0, 8)).toBe("b6099daa");
  expect(quoting?.onText).toBe(true);
  expect(quoting?.quote).toBe(quote);
  expect(post?.id.slice(0, 8)).toBe("18ddeb81");
  expect(post?.onText).toBe(false);
  expect(quoting?.thread).toBe(post?.thread ?? "");
  expect(quoting?.thread.slice(0, 8)).toBe("18ddeb81");
});

test("the comment that answers a quoting reply is in the quoting reply's record and not in the post's", () => {
  expect(shape(threadRecords(commentRow("18ddeb81")))).toEqual([
    { id: "b6099daa", replies: ["fa70efe5"] },
    { id: "18ddeb81", replies: ["718e3e52"] },
  ]);
});

test("each record of a thread that holds two draws its own last activity, the newest record first", () => {
  const [quoting, post] = threadRecords(commentRow("18ddeb81"));
  expect(quoting?.lastActivity).toBe(commentRow("18ddeb81").last_activity_at);
  expect(post?.lastActivity).toBe(post?.replies[0]?.created_at ?? "");
});

test("a reply with a quote to a record on text already joins that record", () => {
  const records = threadRecords(commentRow("c1d04870"));
  expect(shape(records)).toEqual([{ id: "c1d04870", replies: ["39c39145", "b213f6e9"] }]);
  expect(records[0]?.onText).toBe(true);
  expect(records[0]?.quote).toBe(commentRow("c1d04870").comment.anchor?.quote);
});

test("a reply with a quote to a record that a quoting reply began joins that record", () => {
  const row = commentRow("18ddeb81");
  const block = row.replies?.find((reply) => reply.id.startsWith("b6099daa"))?.reply_block;
  const quotes = {
    ...row,
    replies: (row.replies ?? []).map((reply) =>
      reply.id.startsWith("fa70efe5") ? { ...reply, reply_block: block ?? null } : reply
    ),
  };
  expect(shape(threadRecords(quotes))).toEqual([
    { id: "b6099daa", replies: ["fa70efe5"] },
    { id: "18ddeb81", replies: ["718e3e52"] },
  ]);
});

test("answers in a chain stand in one record of a thread written as messages, at every depth", () => {
  const records = threadRecords(movedRow("2dc5b959"));
  expect(shape(records)).toEqual([
    { id: "2dc5b959", replies: ["077c7fbb", "5dde05a0", "5d027993", "ada59c63"] },
  ]);
});

test("answers in a chain that leads to a quoting reply stand in that reply's record", () => {
  const row = movedRow("2dc5b959");
  const block = movedRow("0d7bfef6").replies?.[0]?.reply_block ?? null;
  const quoted = {
    ...row,
    replies: (row.replies ?? []).map((reply) =>
      reply.id.startsWith("077c7fbb") ? { ...reply, reply_block: block } : reply
    ),
  };
  expect(shape(threadRecords(quoted))).toEqual([
    { id: "077c7fbb", replies: ["5dde05a0", "5d027993", "ada59c63"] },
    { id: "2dc5b959", replies: [] },
  ]);
});

test("a thread written as messages is one record of its root and every post under it", () => {
  const row = movedRow("2dc5b959");
  const [only] = threadRecords(row);
  expect(only?.kind).toBe("comment");
  expect(only?.thread).toBe(row.comment.id);
  expect(only?.lastActivity).toBe(row.last_activity_at);
  expect(only?.writes.map((write) => write.id)).toEqual([
    row.comment.id,
    ...(row.replies ?? []).map((reply) => reply.id),
  ]);
});

test("a reply with a quote in a thread written as messages begins a record of its own in its root's thread", () => {
  const row = movedRow("0d7bfef6");
  const records = threadRecords(row);
  expect(shape(records)).toEqual([
    { id: "b788d337", replies: [] },
    { id: "0d7bfef6", replies: [] },
  ]);
  const [quoting, root] = records;
  expect(quoting?.kind).toBe("comment");
  expect(quoting?.onText).toBe(true);
  expect(quoting?.quote).toBe("cut at a word");
  expect(quoting?.thread).toBe(row.comment.id);
  expect(root?.lastActivity).toBe(row.comment.created_at);
});

test("a deleted entry stays in its record, and its time counts toward the record's last activity", () => {
  const row = commentRow("c36ac28f");
  const deleted = (row.replies ?? []).find((reply) => reply.deleted_at !== null);
  expect(deleted).toBeDefined();
  const [record] = threadRecords(row);
  expect(record?.replies.map((reply) => reply.id)).toContain(deleted?.id ?? "");
  expect(record?.lastActivity).toBe(deleted?.created_at ?? "");
  const { last_activity_at: _, ...read } = row;
  expect(threadRecords(read)[0]?.lastActivity).toBe(deleted?.created_at ?? "");
});

test("an ask's record is the ask, its comments and its answer, each a write in time order", () => {
  const row = askRow("59ab65ed");
  const [record] = threadRecords(row);
  expect(record?.kind).toBe("ask");
  expect(record?.thread).toBe(row.id);
  expect(record?.lastActivity).toBe(row.last_activity_at);
  expect(record?.replies.map((reply) => reply.id.slice(0, 8))).toEqual(["1fd5ce6a", "06a1f394"]);
  expect(record?.writes.map((write) => [write.id.slice(0, 8), write.author.id])).toEqual([
    ["59ab65ed", "threads-planner"],
    ["59ab65ed", "alice"],
    ["1fd5ce6a", "threads-planner"],
    ["06a1f394", "alice"],
  ]);
  expect(record?.waitsOn).toBeUndefined();
});

test("each record of an open ask's thread names the person the ask waits on", () => {
  expect(threadRecords(askRow("4b7efdcf"))[0]?.waitsOn).toBe("alice");
});

test("the read of one ask by its id gives the record its page row gives", () => {
  const fromRead = threadRecords(askBody as unknown as AskRead);
  const fromPage = threadRecords(askRow("4b7efdcf"));
  expect(shape(fromRead)).toEqual(shape(fromPage));
  expect(fromRead[0]?.writes).toEqual(fromPage[0]?.writes ?? []);
  expect(fromRead[0]?.lastActivity).toBe(fromPage[0]?.lastActivity ?? "");
});

test("the read of a post by its id gives the records its page row gives", () => {
  const fromRead = threadRecords(commentReplyToBody as unknown as CommentRead);
  expect(shape(fromRead)).toEqual(shape(threadRecords(commentRow("18ddeb81"))));
});

test("the people who wrote in a thread are those the server keeps a read mark for, the same on each of its records", () => {
  const [quoting, post] = threadRecords(commentRow("18ddeb81"));
  const writers = (record: ThreadRecord | undefined) =>
    record?.threadWriters.map((actor) => actor.id) ?? [];
  expect(writers(quoting)).toEqual(["alice", "bob"]);
  expect(writers(post)).toEqual(writers(quoting));
  expect(writers(threadRecords(askRow("59ab65ed"))[0])).toEqual(["alice"]);
  expect(writers(threadRecords(movedRow("cc32fc53"))[0])).toEqual(["bob", "alice"]);
});

test("no entry of any page is in two records, and every entry is in one", () => {
  const sources = [...COMMENT_ROWS, ...MOVED_ROWS, ...ASK_ROWS];
  for (const source of sources) {
    const records = threadRecords(source);
    const held = records.flatMap((record) => [
      ...(record.kind === "ask" ? [] : [record.root.id]),
      ...record.replies.map((reply) => reply.id),
    ]);
    const entries =
      "comment" in source
        ? [source.comment.id, ...(source.replies ?? []).map((reply) => reply.id)]
        : (source.thread?.replies ?? []).map((reply) => reply.id);
    expect([...held].sort()).toEqual([...entries].sort());
  }
});

const KEY = "PDFD720CB-1";

function recordOf(records: readonly ThreadRecord[], prefix: string): ThreadRecord {
  const record = records.find((one) => one.id.startsWith(prefix));
  if (record === undefined) throw new Error(`No record's id begins with ${prefix}.`);
  return record;
}

const QUOTED_BLOCK =
  commentRow("18ddeb81").replies?.find((reply) => reply.id.startsWith("b6099daa"))?.reply_block ??
  null;

test("a record that a reply with a quote begins links to the post that reply answers, in Conversation", () => {
  const post = commentRow("18ddeb81");
  const quoting = recordOf(threadRecords(post), "b6099daa");
  expect(quoting.node).toEqual({ id: post.comment.id, kind: "comment" });
  expect(nodeLink(quoting, KEY)).toBe(`/issues/${KEY}/comments/${post.comment.id}`);
  const moved = movedRow("0d7bfef6");
  const quotingMoved = recordOf(threadRecords(moved), "b788d337");
  expect(quotingMoved.node).toEqual({ id: moved.comment.id, kind: "comment" });
  expect(nodeLink(quotingMoved, KEY)).toBe(`/issues/${KEY}/comments/${moved.comment.id}`);
  for (const root of [
    recordOf(threadRecords(post), "18ddeb81"),
    recordOf(threadRecords(moved), "0d7bfef6"),
  ]) {
    expect(root.node, `${root.id} is on a node`).toBeUndefined();
    expect(nodeLink(root, KEY), `${root.id} links to a node`).toBeUndefined();
  }
});

test("a quoting reply's record links to the entry the reply answers, and to no node where the thread holds no such entry", () => {
  const row = commentRow("18ddeb81");
  const colleague = (row.replies ?? []).find((reply) => reply.id.startsWith("718e3e52"));
  if (colleague === undefined) throw new Error("The post's thread holds no colleague's reply.");
  const answering = (answers: string) => ({
    ...row,
    replies: (row.replies ?? []).map((reply) =>
      reply.id.startsWith("b6099daa") ? { ...reply, answers } : reply
    ),
  });
  expect(recordOf(threadRecords(answering(colleague.id)), "b6099daa").node).toEqual({
    id: colleague.id,
    kind: "comment",
  });
  expect(recordOf(threadRecords(answering("no-such-comment")), "b6099daa").node).toBeUndefined();
});

test("a quoting reply's record in a thread no person wrote in links to no node, since Conversation draws none of it", () => {
  const comments = commentRow("18ddeb81");
  const planner = (comments.replies ?? []).find((reply) => reply.id.startsWith("b6099daa"))?.author;
  if (planner === undefined) throw new Error("The post's thread holds no planner's reply.");
  const agentsComments = {
    ...comments,
    comment: { ...comments.comment, author: planner },
    replies: (comments.replies ?? []).map((reply) => ({ ...reply, author: planner })),
  };
  expect(recordOf(threadRecords(agentsComments), "b6099daa").node).toBeUndefined();
  const moved = movedRow("0d7bfef6");
  const agentsMoved = { ...moved, comment: { ...moved.comment, author: planner } };
  expect(recordOf(threadRecords(agentsMoved), "b788d337").node).toBeUndefined();
});

test("under a question a quoting reply's record links to the entry it answers, and under an approval request only to a comment of a thread a person wrote in", () => {
  const row = askRow("4b7efdcf");
  const thread = row.thread;
  const [reader, planner] = thread?.replies ?? [];
  if (thread === undefined || thread === null || reader === undefined || planner === undefined) {
    throw new Error("The open question holds no two replies.");
  }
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
  expect(recordOf(quoting(null, "approval"), planner.id.slice(0, 8)).node).toBeUndefined();
  expect(recordOf(quoting(reader.id, "approval"), planner.id.slice(0, 8)).node).toEqual({
    id: reader.id,
    kind: "comment",
  });
});
