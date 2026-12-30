import { describe, expect, test } from "bun:test";
import type { CommentThreadPage, MessageThreadPage } from "@legion/contracts";

import { movedThreadPage, withQuotedPostDeleted } from "../../../__tests__/comment-fixture";
import type { CommentRead, CommentWithTrees, MessageRead } from "../../../api/types";
import commentQuoteReplyBody from "./fixtures/comment-quote-reply.json";
import commentsInBody from "./fixtures/comments-in.json";
import messagesBareBody from "./fixtures/messages-bare.json";
import messagesNoneBody from "./fixtures/messages-none.json";
import { focusedEntry, recordChoice } from "./thread-address";
import { threadRecords } from "./thread-records";

const PROJECT = "PDFD720CB";
const CONVERSATION = messagesBareBody as unknown as MessageRead[];
const AGENTS_PAGE = movedThreadPage(messagesNoneBody as unknown as MessageThreadPage);

function threadOf(test: (thread: MessageRead) => boolean, what: string): MessageRead {
  const thread = CONVERSATION.find(test);
  if (thread === undefined) throw new Error(`The captured conversation holds no ${what}.`);
  return thread;
}

const BETWEEN_AGENTS = threadOf(
  ({ message }) => message.author.kind === "session" && message.target !== null,
  "thread between agents"
);
const NOTE = threadOf(
  ({ message, replies }) =>
    message.author.kind === "session" &&
    message.target === null &&
    !message.author.id.startsWith("legion-daemon:") &&
    (replies ?? []).length === 0,
  "agent's note"
);
const DAEMON = threadOf(
  ({ message }) => message.author.id === `legion-daemon:${PROJECT}`,
  "thread the Legion daemon began"
);
const ANCHOR = (commentsInBody as unknown as CommentThreadPage).threads?.find(
  ({ comment }) => comment.anchor !== null
)?.comment.anchor;
if (!ANCHOR) throw new Error("The captured comments hold none on a document's text.");
const { reply_block: QUOTED } = (commentQuoteReplyBody as unknown as CommentRead).comment;
const PERSON = threadOf(
  ({ message, replies }) => message.author.kind === "user" && (replies ?? []).length > 0,
  "thread a person began"
);

function choicesOf(thread: MessageRead): string[] {
  const page = movedThreadPage({
    before: null,
    remaining: 0,
    threads: [{ last_activity_at: thread.message.created_at, ...thread }],
  } as unknown as MessageThreadPage);
  return (page.threads ?? []).flatMap((row) =>
    threadRecords(row).map((record) => recordChoice(record, PROJECT))
  );
}

describe("the choice a record opens under", () => {
  test("a thread between agents opens under Agents", () => {
    const row = AGENTS_PAGE.threads?.[0];
    expect(row?.comment.id).toBe(BETWEEN_AGENTS.message.id);
    const records = row === undefined ? [] : threadRecords(row);
    expect(records.map((record) => recordChoice(record, PROJECT))).toEqual(["agents"]);
  });

  test("an agent's note opens under Agents, and a thread a person wrote in under All", () => {
    expect(choicesOf(NOTE)).toEqual(["agents"]);
    expect(choicesOf(PERSON)).toEqual(["all"]);
  });

  type Shape = (comment: CommentWithTrees) => CommentWithTrees;
  const same: Shape = (comment) => comment;
  const quoting: Shape = (reply) => ({ ...reply, reply_block: QUOTED });
  test.each<[string, Shape, Shape]>([
    ["rests on a document's text", (root) => ({ ...root, anchor: ANCHOR }), same],
    ["quotes a post in a reply", same, quoting],
    ["quotes a deleted post in a reply", same, (reply) => withQuotedPostDeleted(quoting(reply))],
  ])("a thread between agents that %s opens under All, each of its records", (_, root, reply) => {
    const row = AGENTS_PAGE.threads?.[0];
    const [answer, ...later] = row?.replies ?? [];
    if (row === undefined || answer === undefined) throw new Error("The page holds no answer.");
    const records = threadRecords({
      ...row,
      comment: root(row.comment),
      replies: [reply(answer), ...later],
    });
    expect(records.length).toBeGreaterThan(0);
    expect(records.map((record) => recordChoice(record, PROJECT))).toEqual(
      records.map(() => "all")
    );
  });

  test("a thread the Legion daemon began that only agents wrote in opens under All", () => {
    const agentsOnly: MessageRead = {
      ...DAEMON,
      replies: (DAEMON.replies ?? []).filter((reply) => reply.author.kind !== "user"),
    };
    expect(choicesOf(agentsOnly)).toEqual(["all"]);
  });
});

test("the history state names the entry it focuses, and any other state names none", () => {
  expect(focusedEntry({ threadEntry: NOTE.message.id })).toBe(NOTE.message.id);
  for (const state of [null, undefined, "note", { threadEntry: 7 }, { entry: NOTE.message.id }]) {
    expect(focusedEntry(state)).toBeUndefined();
  }
});
