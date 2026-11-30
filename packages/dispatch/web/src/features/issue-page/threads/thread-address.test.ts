import { describe, expect, test } from "bun:test";
import type { MessageThreadPage } from "@legion/contracts";

import type { WholeList } from "../../../api/client";
import type { MessageThreadV2 } from "../../../api/types";
import messagesBareBody from "./fixtures/messages-bare.json";
import messagesInBody from "./fixtures/messages-in.json";
import messagesNoneBody from "./fixtures/messages-none.json";
import { focusedEntry, messageRecord, recordChoice } from "./thread-address";
import { threadRecords } from "./thread-records";

/**
 * Where an address opens a record of Threads (dispatch://INFRA-5704/spec#b-r-addresses, R12),
 * over the server's answers captured at the stack base (`fixtures/README.md`): the choice a record
 * opens under, and the record `/messages/<id>` opens in Threads.
 */

const PROJECT = "PDFD720CB";
/** The issue's conversation as the outline reads it: every root with its replies, the rows of
 *  `GET /api/v2/issues/{key}/messages` (`api.listIssueMessages`). */
const CONVERSATION = (messagesBareBody as unknown as WholeList<"/api/v2/issues/{key}/messages">)
  .items;
const AGENTS_PAGE = messagesNoneBody as unknown as MessageThreadPage;
const IN_PAGE = messagesInBody as unknown as MessageThreadPage;

function threadOf(test: (thread: MessageThreadV2) => boolean, what: string): MessageThreadV2 {
  const thread = CONVERSATION.find(test);
  if (thread === undefined) throw new Error(`The captured conversation holds no ${what}.`);
  return thread;
}

/** The thread an agent began to another agent's session, which only agents wrote in. */
const BETWEEN_AGENTS = threadOf(
  ({ author, target }) => author.kind === "session" && target !== null,
  "thread between agents"
);
/** The agent's note: a root with no target that no person answered. */
const NOTE = threadOf(
  ({ author, replies, target }) =>
    author.kind === "session" &&
    target === null &&
    !author.id.startsWith("legion-daemon:") &&
    (replies ?? []).length === 0,
  "agent's note"
);
/** The thread the Legion daemon began, which the reader replied in. */
const DAEMON = threadOf(
  ({ author }) => author.id === `legion-daemon:${PROJECT}`,
  "thread the Legion daemon began"
);
/** A thread the reader began, which an agent answered. */
const PERSON = threadOf(
  ({ author, replies }) => author.kind === "user" && (replies ?? []).length > 0,
  "thread a person began"
);

/** `thread` with a person's reply added: the reader's reply of `PERSON`, made an answer to
 *  `thread`'s root. */
function answeredByPerson(thread: MessageThreadV2): MessageThreadV2 {
  const reply = (PERSON.replies ?? []).find(({ author }) => author.kind === "user");
  if (reply === undefined) throw new Error("The thread a person began holds no person's reply.");
  return {
    ...thread,
    replies: [...(thread.replies ?? []), { ...reply, in_reply_to: thread.id }],
  };
}

describe("the choice a record opens under", () => {
  test("a thread between agents opens under Agents", () => {
    const row = AGENTS_PAGE.threads?.[0];
    expect(row?.message.id).toBe(BETWEEN_AGENTS.id);
    const records = row === undefined ? [] : threadRecords(row);
    expect(records.map((record) => recordChoice(record, PROJECT))).toEqual(["agents"]);
  });

  test("an agent's note and a thread a person wrote in open under All", () => {
    for (const row of IN_PAGE.threads ?? []) {
      for (const record of threadRecords(row)) {
        expect(recordChoice(record, PROJECT), `${record.id} opens under Agents`).toBe("all");
      }
    }
    expect(
      (IN_PAGE.threads ?? []).some((row) => row.message.id === NOTE.id),
      "All's page holds no agent's note"
    ).toBe(true);
  });

  test("a thread the Legion daemon began that only agents wrote in opens under All", () => {
    const agentsOnly: MessageThreadV2 = {
      ...DAEMON,
      replies: (DAEMON.replies ?? []).filter((reply) => reply.author.kind !== "user"),
    };
    expect(threadRecords(agentsOnly).map((record) => recordChoice(record, PROJECT))).toEqual([
      "all",
    ]);
  });
});

describe("the record /messages/<id> opens in Threads", () => {
  test("a reply of a thread between agents opens its thread's record", () => {
    const reply = BETWEEN_AGENTS.replies?.[0]?.id ?? "";
    expect(messageRecord(reply, CONVERSATION, PROJECT)).toBe(BETWEEN_AGENTS.id);
    expect(messageRecord(BETWEEN_AGENTS.id, CONVERSATION, PROJECT)).toBe(BETWEEN_AGENTS.id);
  });

  test("an agent's note opens its own record", () => {
    expect(messageRecord(NOTE.id, CONVERSATION, PROJECT)).toBe(NOTE.id);
  });

  test("an agent's note that a person answered opens as on main", () => {
    const answered = answeredByPerson(NOTE);
    for (const message of [answered, ...(answered.replies ?? [])]) {
      expect(messageRecord(message.id, [answered], PROJECT), message.id).toBeUndefined();
    }
  });

  test("a message of a thread between agents that a person wrote in opens as on main", () => {
    const written = answeredByPerson(BETWEEN_AGENTS);
    for (const message of [written, ...(written.replies ?? [])]) {
      expect(messageRecord(message.id, [written], PROJECT), message.id).toBeUndefined();
    }
  });

  test("a message of a thread a person wrote in opens as on main", () => {
    for (const message of [PERSON, ...(PERSON.replies ?? [])]) {
      expect(messageRecord(message.id, CONVERSATION, PROJECT), message.id).toBeUndefined();
    }
  });

  test("a message of a thread the Legion daemon began opens as on main, whoever wrote in it", () => {
    const agentsOnly: MessageThreadV2 = {
      ...DAEMON,
      replies: (DAEMON.replies ?? []).filter((reply) => reply.author.kind !== "user"),
    };
    for (const conversation of [CONVERSATION, [agentsOnly]]) {
      expect(messageRecord(DAEMON.id, conversation, PROJECT)).toBeUndefined();
    }
  });

  test("a message the conversation does not hold, or a conversation not read yet, opens nothing", () => {
    expect(messageRecord("00000000-0000-4000-8000-000000000000", CONVERSATION, PROJECT)).toBe(
      undefined
    );
    expect(messageRecord(NOTE.id, undefined, PROJECT)).toBeUndefined();
  });
});

test("the history state names the entry it focuses, and any other state names none", () => {
  expect(focusedEntry({ threadEntry: NOTE.id })).toBe(NOTE.id);
  for (const state of [null, undefined, "note", { threadEntry: 7 }, { entry: NOTE.id }]) {
    expect(focusedEntry(state)).toBeUndefined();
  }
});
