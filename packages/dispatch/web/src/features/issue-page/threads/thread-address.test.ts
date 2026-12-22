import { describe, expect, test } from "bun:test";
import type { MessageThreadPage } from "@legion/contracts";

import { movedThreadPage } from "../../../__tests__/comment-fixture";
import type { MessageRead } from "../../../api/types";
import messagesBareBody from "./fixtures/messages-bare.json";
import messagesNoneBody from "./fixtures/messages-none.json";
import { focusedEntry, recordChoice } from "./thread-address";
import { threadRecords } from "./thread-records";

/**
 * Where an address opens a record of Threads (dispatch://INFRA-5704/spec#b-r-addresses, R12),
 * over the server's answers captured at the stack base (`fixtures/README.md`): the choice a record
 * opens under. Every message is the comment with its id, so a carried message thread is a comment
 * record and opens by the rule for comment records.
 */

const PROJECT = "PDFD720CB";
/** The issue's conversation as the base's message read answered it: every root with its replies. */
const CONVERSATION = messagesBareBody as unknown as MessageRead[];
/** Agents' first page at the base, read as release 1's comment page (`movedThreadPage`). */
const AGENTS_PAGE = movedThreadPage(messagesNoneBody as unknown as MessageThreadPage);

function threadOf(test: (thread: MessageRead) => boolean, what: string): MessageRead {
  const thread = CONVERSATION.find(test);
  if (thread === undefined) throw new Error(`The captured conversation holds no ${what}.`);
  return thread;
}

/** The thread an agent began to another agent's session, which only agents wrote in. */
const BETWEEN_AGENTS = threadOf(
  ({ message }) => message.author.kind === "session" && message.target !== null,
  "thread between agents"
);
/** The agent's note: a root with no target that no person answered. */
const NOTE = threadOf(
  ({ message, replies }) =>
    message.author.kind === "session" &&
    message.target === null &&
    !message.author.id.startsWith("legion-daemon:") &&
    (replies ?? []).length === 0,
  "agent's note"
);
/** The thread the Legion daemon began, which the reader replied in. */
const DAEMON = threadOf(
  ({ message }) => message.author.id === `legion-daemon:${PROJECT}`,
  "thread the Legion daemon began"
);
/** A thread the reader began, which an agent answered. */
const PERSON = threadOf(
  ({ message, replies }) => message.author.kind === "user" && (replies ?? []).length > 0,
  "thread a person began"
);

/** The choices the records of the carried thread `thread` open under. */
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

  // A carried agent's note is a comment thread no person wrote in, as Agents lists it.
  test("an agent's note opens under Agents, and a thread a person wrote in under All", () => {
    expect(choicesOf(NOTE)).toEqual(["agents"]);
    expect(choicesOf(PERSON)).toEqual(["all"]);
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
