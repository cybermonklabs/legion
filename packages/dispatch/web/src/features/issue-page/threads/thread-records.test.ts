import { expect, test } from "bun:test";
import type {
  AskThreadPage,
  AskThreadRow,
  CommentThreadPage,
  CommentThreadRow,
  MessageRead,
  MessageThreadPage,
  MessageThreadRow,
} from "@legion/contracts";

import type { AskRead, CommentRead } from "../../../api/types";
import askBody from "./fixtures/ask.json";
import approvalBody from "./fixtures/asks-approval.json";
import decisionBody from "./fixtures/asks-decision-block.json";
import asksThreadBody from "./fixtures/asks-thread.json";
import commentReplyToBody from "./fixtures/comment-reply-to.json";
import commentsInBody from "./fixtures/comments-in.json";
import commentsInBeforeBody from "./fixtures/comments-in-before.json";
import changedBody from "./fixtures/comments-orphaned-changed.json";
import deletedBody from "./fixtures/comments-orphaned-deleted.json";
import resolvedBody from "./fixtures/comments-resolved.json";
import eventsBody from "./fixtures/events.json";
import meStateBody from "./fixtures/me-state.json";
import messagesInBody from "./fixtures/messages-in.json";
import messagesNoneBody from "./fixtures/messages-none.json";
import noteBody from "./fixtures/messages-note.json";
import repliesUnreadBody from "./fixtures/replies-unread.json";
import { messageRecordPage } from "./message-record-page";
import { orphanedRow } from "./thread-fixtures";
import { type MarkReads, recordUnread } from "./thread-marks";
import { nodeLink, type ThreadRecord, threadRecords } from "./thread-records";

// The pages the server answered at the stack base (fixtures/README.md).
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
  const [quoting, post] = threadRecords(commentRow("18ddeb81"));
  expect(quoting?.id.slice(0, 8)).toBe("b6099daa");
  expect(quoting?.onText).toBe(true);
  expect(quoting?.quote).toBe("twenty threads");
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
  // The reviewer's answer to the quoting reply is the thread's last write, and the colleague's
  // reply is the post's.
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
  // A copy of the post's thread whose reviewer's answer to the planner's quoting reply quotes a
  // block of it, with the planner's own reply block.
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

test("answers in a chain stand in one record of a message thread, at every depth", () => {
  const records = threadRecords(messageRow("2dc5b959"));
  expect(shape(records)).toEqual([
    { id: "2dc5b959", replies: ["077c7fbb", "5dde05a0", "5d027993", "ada59c63"] },
  ]);
});

test("answers in a chain that leads to a quoting reply stand in that reply's record", () => {
  // A copy of the thread whose planner's first reply quotes a block of the reader's message,
  // with the tester's reply block of the other thread: the reader's answer to it and the
  // planner's two answers to the reader lead to it.
  const row = messageRow("2dc5b959");
  const block = messageRow("0d7bfef6").replies?.[0]?.reply_block ?? null;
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

test("a message thread is one record of its root and every message under it", () => {
  const row = messageRow("2dc5b959");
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
  const row = messageRow("0d7bfef6");
  const records = threadRecords(row);
  expect(shape(records)).toEqual([
    { id: "b788d337", replies: [] },
    { id: "0d7bfef6", replies: [] },
  ]);
  const [quoting, root] = records;
  expect(quoting?.kind).toBe("message");
  expect(quoting?.onText).toBe(true);
  expect(quoting?.quote).toBe("cut at a word");
  expect(quoting?.thread).toBe(row.message.id);
  expect(root?.lastActivity).toBe(row.message.created_at);
});

test("a deleted entry stays in its record, and its time counts toward the record's last activity", () => {
  const row = commentRow("c36ac28f");
  const deleted = (row.replies ?? []).find((reply) => reply.deleted_at !== null);
  expect(deleted).toBeDefined();
  const [record] = threadRecords(row);
  expect(record?.replies.map((reply) => reply.id)).toContain(deleted?.id ?? "");
  expect(record?.lastActivity).toBe(deleted?.created_at ?? "");
  // Read as one thread by its id, which carries no `last_activity_at`, the record finds the same
  // time from its own writes.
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
  // The server's triggers keep a mark for a person alone: the agents who replied hold none.
  const [quoting, post] = threadRecords(commentRow("18ddeb81"));
  const writers = (record: ThreadRecord | undefined) =>
    record?.threadWriters.map((actor) => actor.id) ?? [];
  expect(writers(quoting)).toEqual(["alice", "bob"]);
  expect(writers(post)).toEqual(writers(quoting));
  // The planner asked, and the reader replied and answered: an answer is a write in the thread.
  expect(writers(threadRecords(askRow("59ab65ed"))[0])).toEqual(["alice"]);
  // The colleague began the thread the reader replied in.
  expect(writers(threadRecords(messageRow("cc32fc53"))[0])).toEqual(["bob", "alice"]);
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
const KEY = "PDFD720CB-1";

/** The record of `records` whose id begins with `prefix`. */
function recordOf(records: readonly ThreadRecord[], prefix: string): ThreadRecord {
  const record = records.find((one) => one.id.startsWith(prefix));
  if (record === undefined) throw new Error(`No record's id begins with ${prefix}.`);
  return record;
}

/** The block the planner's reply quotes of the post (`18ddeb81`), for a copy of another thread
 *  whose reply quotes a block. */
const QUOTED_BLOCK =
  commentRow("18ddeb81").replies?.find((reply) => reply.id.startsWith("b6099daa"))?.reply_block ??
  null;

test("a record that a reply with a quote begins links to the post that reply answers, in Conversation", () => {
  const post = commentRow("18ddeb81");
  const quoting = recordOf(threadRecords(post), "b6099daa");
  expect(quoting.node).toEqual({ id: post.comment.id, kind: "comment" });
  expect(nodeLink(quoting, KEY)).toBe(`/issues/${KEY}/comments/${post.comment.id}`);
  const message = messageRow("0d7bfef6");
  const quotingMessage = recordOf(threadRecords(message), "b788d337");
  expect(quotingMessage.node).toEqual({ id: message.message.id, kind: "message" });
  expect(nodeLink(quotingMessage, KEY)).toBe(`/issues/${KEY}/messages/${message.message.id}`);
  // The post's own record and the message's are on no text, so neither links to a node.
  for (const root of [
    recordOf(threadRecords(post), "18ddeb81"),
    recordOf(threadRecords(message), "0d7bfef6"),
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
  const messages = messageRow("0d7bfef6");
  const agentsMessages = { ...messages, message: { ...messages.message, author: planner } };
  expect(recordOf(threadRecords(agentsMessages), "b788d337").node).toBeUndefined();
});

test("under a question a quoting reply's record links to the entry it answers, and under an approval request only to a comment of a thread a person wrote in", () => {
  const row = askRow("4b7efdcf");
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

test("the captured approval and decision remain ask records owned by the card, with their complete threads", () => {
  const approval = approvalBody as AskRead;
  const decision = decisionBody[0] as AskThreadRow;
  const first = threadRecords(approval)[0];
  const second = threadRecords(decision)[0];
  expect(first?.kind).toBe("ask");
  expect(first?.root).toBe(approval.ask);
  expect(first?.replies).toEqual(approval.replies ?? []);
  expect(second?.kind).toBe("ask");
  expect(second?.root).toBe(decision);
  expect(second?.replies).toEqual(decision.thread?.replies ?? []);
});

test("the captured changed and deleted anchors keep the server's block-deleted fact and quote", () => {
  for (const capture of [changedBody, deletedBody]) {
    const row = capture.thread as CommentThreadRow;
    if (row.comment.anchor === null) throw new Error("The captured comment has no anchor.");
    const [record] = threadRecords(orphanedRow(capture));
    if (record?.kind !== "comment") throw new Error("The captured comment gave no comment record.");
    expect(record.quote).toBe(row.comment.anchor.quote);
    expect(record.root.anchor?.block_deleted).toBe(capture.block_status === 404);
    expect(record.replies).toEqual(row.replies ?? []);
  }
});

test("the captured resolved thread keeps its resolver, and a note keeps every reply even after a person joins", () => {
  const [resolved] = threadRecords(resolvedBody[0] as CommentThreadRow);
  const note = noteBody as MessageRead;
  const [record] = threadRecords(note);
  if (resolved?.kind !== "comment" || record?.kind !== "message")
    throw new Error("The captured records have the wrong kind.");
  expect(resolved.root.resolved).toBe(true);
  expect(resolved.root.resolved_by).toEqual(resolvedBody[0]?.comment.resolved_by);
  expect(resolved.root.resolved_at).toBe(resolvedBody[0]?.comment.resolved_at ?? "");
  expect(record.root.target).toBeNull();
  expect(record.replies).toEqual(note.replies ?? []);
  expect(record.writes.map((write) => write.id)).toEqual([
    note.message.id,
    ...(note.replies ?? []).map((reply) => reply.id),
  ]);
});

test("cached message membership projects only requested ids and the addressed entry, keeping per-record metadata and page copies", () => {
  const source = messageRow("2dc5b959");
  const [first, second, third, fourth] = source.replies ?? [];
  if (first === undefined || second === undefined || third === undefined || fourth === undefined) {
    throw new Error("The captured message thread holds fewer than four replies.");
  }
  const block = messageRow("0d7bfef6").replies?.[0]?.reply_block;
  if (block === null || block === undefined) throw new Error("The captured reply has no quote.");
  const quoted = { ...first, reply_block: block };
  const conversation: MessageRead = {
    message: source.message,
    replies: [quoted, second, third, fourth],
  };
  const changed = { ...fourth, body: "The page's current words.", deleted_at: fourth.created_at };
  const page = {
    message: source.message,
    replies: [third, changed],
    replies_before: third.id,
    replies_remaining: 2,
  };
  const projected = messageRecordPage(page, [conversation], quoted.id);
  const quote = projected.records.find((record) => record.id === quoted.id);
  const post = projected.records.find((record) => record.id === source.message.id);
  const complete = threadRecords({ ...conversation, replies: [quoted, second, third, changed] });
  expect(projected.thread).toEqual(complete);
  expect(quote?.root).toBe(quoted);
  expect(quote?.replies.map((reply) => reply.id)).toEqual([third.id, fourth.id]);
  expect(quote?.replies[1]).toBe(changed);
  expect(quote?.earlier).toBe(1);
  expect(post?.replies).toEqual([]);
  expect(post?.earlier).toBe(0);
  const whole = complete.find((record) => record.id === quoted.id);
  expect(quote?.authors).toEqual(whole?.authors);
  expect(quote?.threadWriters).toEqual(whole?.threadWriters);
  expect(quote?.writes).toEqual(whole?.writes);
  expect(quote?.node).toEqual(whole?.node);
  expect(projected.parents[second.id]).toEqual(second.author);
  const marks: MarkReads = {
    events: {
      pageParams: [null],
      pages: [eventsBody as unknown as MarkReads["events"]["pages"][number]],
    },
    issueKey: source.message.issue_key ?? "",
    issueOpen: true,
    reader: "alice",
    replies: repliesUnreadBody as unknown as MarkReads["replies"],
    state: meStateBody as unknown as MarkReads["state"],
  };
  if (quote === undefined || whole === undefined || post === undefined) {
    throw new Error("The projection lost one of the message records.");
  }
  expect(recordUnread(quote, marks)).toEqual(recordUnread(whole, marks));
  expect(recordUnread(quote, marks)).toEqual(new Set([third.id, fourth.id]));
  expect(recordUnread(post, marks)).not.toContain(third.id);
  const supplemented = messageRecordPage(page, [conversation], second.id);
  const addressed = supplemented.records.find((record) => record.id === quoted.id);
  expect(addressed?.replies.map((reply) => reply.id)).toEqual([second.id, third.id, fourth.id]);
  expect(addressed?.earlier).toBe(0);
  const paged = messageRecordPage(
    { ...page, replies: [quoted, second, third, changed], replies_remaining: 0 },
    [conversation],
    second.id
  ).records.find((record) => record.id === quoted.id);
  expect(paged?.replies.map((reply) => reply.id)).toEqual([second.id, third.id, fourth.id]);
  expect(paged?.earlier).toBe(0);
});

test("bounded ask, comment and message reads retain omitted authors and personal mark membership", () => {
  const oldWriter = { id: "old-only", kind: "user" } as const;
  const sources = [
    {
      ...askBody,
      replies: [],
      authors: [askBody.ask.author, oldWriter],
      thread_writers: [oldWriter],
      replies_remaining: 17,
    },
    {
      ...commentReplyToBody,
      replies: [],
      authors: [commentReplyToBody.comment.author, oldWriter],
      thread_writers: [oldWriter],
      replies_remaining: 17,
    },
    {
      message: messageRow("2dc5b959").message,
      replies: [],
      authors: [messageRow("2dc5b959").message.author, oldWriter],
      thread_writers: [oldWriter],
      replies_remaining: 17,
    },
  ];
  for (const source of sources) {
    const [record] = threadRecords(source as AskRead | CommentRead | MessageRead);
    expect(record?.earlier).toBe(17);
    expect(record?.authors).toContainEqual(oldWriter);
    expect(record?.threadWriters).toContainEqual(oldWriter);
  }
});

test("bounded ask participants include a resolver without treating a resolution alone as personal membership", () => {
  const writer = { kind: "user", id: "old-only" } as const;
  const resolver = { kind: "user", id: "resolver-only" } as const;
  const [record] = threadRecords({
    ...askBody,
    ask: {
      ...askBody.ask,
      state: "resolved",
      resolution: {
        actor: resolver,
        at: "2026-11-26T12:00:00.000000Z",
        kind: "resolved",
        reason: "Settled.",
      },
    },
    authors: [askBody.ask.author, writer, resolver],
    replies: [],
    replies_remaining: 17,
    thread_writers: [writer],
  } as AskRead);
  expect(record?.authors).toContainEqual(resolver);
  expect(record?.threadWriters).toEqual([writer]);
});
