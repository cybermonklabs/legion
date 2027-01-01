import { describe, expect, test } from "bun:test";
import type { CommentThreadPage, CommentThreadRow } from "@legion/contracts";

import { commentThreadPage } from "../../../__tests__/comment-fixture";
import type { CommentWithTrees } from "../../../api/types";
import commentsMovedBareBody from "./fixtures/comments-moved-bare.json";
import commentsMovedNoneBody from "./fixtures/comments-moved-none.json";
import { recordChoice } from "./thread-address";
import { threadRecords } from "./thread-records";

const PROJECT = "PDFD720CB";
const CONVERSATION = [
  ...(commentThreadPage(commentsMovedBareBody as unknown as CommentWithTrees[]).threads ?? []),
].reverse();
const AGENTS_PAGE = commentsMovedNoneBody as unknown as CommentThreadPage;

function threadOf(test: (thread: CommentThreadRow) => boolean, what: string): CommentThreadRow {
  const thread = CONVERSATION.find(test);
  if (thread === undefined) throw new Error(`The captured conversation holds no ${what}.`);
  return thread;
}

const BETWEEN_AGENTS = threadOf(
  ({ comment }) => comment.author.kind === "session" && comment.addressed_to !== undefined,
  "thread between agents"
);
const NOTE = threadOf(
  ({ comment, replies }) =>
    comment.author.kind === "session" &&
    comment.addressed_to === undefined &&
    !comment.author.id.startsWith("legion-daemon:") &&
    (replies ?? []).length === 0,
  "agent's note"
);
const DAEMON = threadOf(
  ({ comment }) => comment.author.id === `legion-daemon:${PROJECT}`,
  "thread the Legion daemon began"
);
const PERSON = threadOf(
  ({ comment, replies }) => comment.author.kind === "user" && (replies ?? []).length > 0,
  "thread a person began"
);

function choicesOf(thread: CommentThreadRow): string[] {
  return threadRecords(thread).map((record) => recordChoice(record, PROJECT));
}

describe("the choice a record opens under", () => {
  test("a thread between agents opens under Agents", () => {
    const row = AGENTS_PAGE.threads?.[0];
    expect(row?.comment.id).toBe(BETWEEN_AGENTS.comment.id);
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
    const agentsOnly: CommentThreadRow = {
      ...DAEMON,
      replies: (DAEMON.replies ?? []).filter((reply) => reply.author.kind !== "user"),
    };
    expect(choicesOf(agentsOnly)).toEqual(["all"]);
  });
});
