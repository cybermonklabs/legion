import { describe, expect, test } from "bun:test";
import type { CommentWithTrees, MessageRead, MessageThreadPage } from "@legion/contracts";

import { movedMessage, movedThreadPage } from "../../../__tests__/comment-fixture";
import messagesBareBody from "./fixtures/messages-bare.json";
import messagesNoneBody from "./fixtures/messages-none.json";
import { recordChoice } from "./thread-address";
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

  test("an agent's note opens under All, and its comment to nobody under Agents", () => {
    const note = movedMessage(NOTE.message);
    const choiceOf = (comment: CommentWithTrees) =>
      threadRecords({ comment, replies: [] }).map((record) => recordChoice(record, PROJECT));
    expect(choiceOf(note)).toEqual(["all"]);
    expect(
      choiceOf({
        ...note,
        mentions: [
          {
            added_at: note.created_at,
            delivery: "steer",
            session_id: null,
            target: "role:reviewer",
          },
        ],
      }),
      "a mention that an edit added"
    ).toEqual(["all"]);
    expect(choiceOf({ ...note, moved: false })).toEqual(["agents"]);
    expect(choiceOf({ ...note, moved: false, note: true })).toEqual(["all"]);
  });

  test("a note that Dispatch left on the issue opens under All, whichever release wrote it", () => {
    const note: CommentWithTrees = {
      ...movedMessage(NOTE.message),
      author: { id: "dispatch-outbox", kind: "system" },
    };
    const choiceOf = (comment: CommentWithTrees) =>
      threadRecords({ comment, replies: [] }).map((record) => recordChoice(record, PROJECT));
    expect(choiceOf(note)).toEqual(["all"]);
    expect(choiceOf({ ...note, moved: false, note: true })).toEqual(["all"]);
    expect(choiceOf({ ...note, moved: false }), "its comment on the issue's state").toEqual([
      "agents",
    ]);
  });

  test("a thread a person wrote in opens under All", () => {
    expect(choicesOf(PERSON)).toEqual(["all"]);
  });

  test.each([
    ["rests on a document's text", { anchor: { quote: "The mirror's clock" } }, {}],
    ["quotes a post in a reply", {}, { reply_block: { quote: "its own clock" } }],
    ["quotes a deleted post in a reply", {}, { reply_block: { quote_withheld: true } }],
  ])("a thread between agents that %s opens under All, each of its records", (_, root, reply) => {
    const row = AGENTS_PAGE.threads?.[0];
    const [answer, ...later] = row?.replies ?? [];
    if (row === undefined || answer === undefined) throw new Error("The page holds no answer.");
    const records = threadRecords({
      ...row,
      comment: { ...row.comment, ...root } as CommentWithTrees,
      replies: [{ ...answer, ...reply } as CommentWithTrees, ...later],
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
