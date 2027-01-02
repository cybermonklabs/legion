import { expect, test } from "bun:test";
import type { Actor, Ask, Comment } from "@legion/contracts";
import { historyHoldsReply, historyIds } from "./agents-only";

const PERSON: Actor = { id: "alice", kind: "user" };
const AGENT: Actor = { id: "planner", kind: "session" };
const REVIEWER: Actor = { id: "reviewer", kind: "session" };
const DAEMON: Actor = { id: "legion-daemon:CORE", kind: "session" };

const TIED = {
  artifact_id: "spec",
  block_id: null,
  mark_id: "mark-1",
  orphaned: false,
  quote: "The words it is tied to.",
  version: 1,
};

type Turn = Pick<Comment, "anchor" | "ask_id" | "author" | "id" | "reply_to">;

function comment(id: string, author: Actor, over: Partial<Turn> = {}): Turn {
  return { anchor: null, ask_id: null, author, id, reply_to: null, ...over };
}

function ids(comments: readonly Turn[], asks: readonly Pick<Ask, "id" | "kind">[] = []): string[] {
  return [...historyIds(comments, asks)].sort();
}

test("a thread whose head the Legion daemon wrote is in the set with every reply, a person's included", () => {
  const head = comment("daemon", DAEMON);
  const agent = comment("agent-reply", AGENT, { reply_to: "daemon" });
  const person = comment("person-reply", PERSON, { reply_to: "daemon" });

  expect(ids([head, agent])).toEqual(["agent-reply", "daemon"]);
  expect(
    ids([head, agent, person]),
    "a person's reply took the daemon's thread out of the set"
  ).toEqual(["agent-reply", "daemon", "person-reply"]);
});

test("a carried thread only agents wrote in is in the set, and one a person wrote in is not", () => {
  const note = comment("note", AGENT);
  const noteReply = comment("note-reply", REVIEWER, { reply_to: "note" });
  const between = comment("between", AGENT);
  const betweenReply = comment("between-reply", REVIEWER, { reply_to: "between" });
  const betweenAnswered = comment("between-answered", PERSON, { reply_to: "between" });
  const asked = comment("asked", PERSON);
  const askedReply = comment("asked-reply", REVIEWER, { reply_to: "asked" });

  expect(ids([note, noteReply, between, betweenReply, asked, askedReply])).toEqual([
    "between",
    "between-reply",
    "note",
    "note-reply",
  ]);
  expect(
    ids([note, noteReply, between, betweenReply, betweenAnswered, asked, askedReply]),
    "a person's reply left a carried thread between agents in the set"
  ).toEqual(["note", "note-reply"]);
});

test("an agents' comment thread whose head has an anchor is not in the set, and one under an approval request is", () => {
  const tied = comment("tied", AGENT, { anchor: TIED });
  const tiedReply = comment("tied-reply", REVIEWER, { reply_to: "tied" });
  const underRequest = comment("under-request", AGENT, { ask_id: "approval-1" });

  expect(ids([tied, tiedReply, underRequest], [{ id: "approval-1", kind: "approval" }])).toEqual([
    "under-request",
  ]);
});

test("an agents' post is in the set until a person writes in it, and replies whose head is not read are not", () => {
  const post = comment("post", AGENT);
  const reply = comment("post-reply", REVIEWER, { reply_to: "post" });
  const person = comment("person-reply", PERSON, { reply_to: "post" });
  const headless = comment("headless-reply", AGENT, { reply_to: "unread-head" });

  expect(ids([post, reply, headless])).toEqual(["post", "post-reply"]);
  expect(ids([post, reply, person, headless])).toEqual([]);
});

test("a person's reply to a turn of an agents' comment thread is not the history's, and one to a turn of the daemon's thread is", () => {
  const comments = [
    comment("post", AGENT),
    comment("post-reply", REVIEWER, { reply_to: "post" }),
    comment("under-request", AGENT, { ask_id: "approval-1" }),
    comment("daemon", DAEMON),
    comment("agent-reply", AGENT, { reply_to: "daemon" }),
  ];
  const asks = [{ id: "approval-1", kind: "approval" }];

  expect(ids(comments, asks), "the reads before the reply").toEqual([
    "agent-reply",
    "daemon",
    "post",
    "post-reply",
    "under-request",
  ]);
  expect(
    ["post", "post-reply", "under-request"].filter((id) =>
      historyHoldsReply({ id, kind: "comment" }, comments, asks)
    ),
    "a person's reply left an agents' comment thread in the history"
  ).toEqual([]);
  expect(
    ["daemon", "agent-reply"].filter((id) =>
      historyHoldsReply({ id, kind: "comment" }, comments, asks)
    ),
    "a person's reply took the daemon's thread out of the history"
  ).toEqual(["daemon", "agent-reply"]);
});
