import { expect, test } from "bun:test";

import type { Actor } from "../../../api/types";
import { fixtureRecord as record } from "./thread-fixtures";
import { threadRow } from "./thread-row";

// The pages the server answered at the stack base (fixtures/README.md), on the project whose
// Legion daemon replied in the reader's remark.
const PROJECT = "P45649706";

/** The page's name of an author stands here as the session's title, else the actor's id. */
const names = {
  author: (actor: Actor) => actor.origin?.session_title ?? actor.id,
  project: PROJECT,
};

test("a row names its record's kind in the page's words", () => {
  expect(threadRow(record("514264e2"), names).kind).toBe("Question");
  expect(threadRow(record("98a93a5d"), names).kind).toBe("Comment");
  expect(threadRow(record("5d7c54dd"), names).kind).toBe("Comment on text");
  expect(threadRow(record("94b4981a"), names).kind).toBe("Comment on text");
  expect(threadRow(record("9cec72c0"), names).kind).toBe("Message");
  expect(threadRow(record("d391f0f2"), names).kind).toBe("Message");
});

test("a message whose root targets an agent names that agent: a role by its token, a session as the row names its author", () => {
  expect(threadRow(record("ded250ff"), names).kind).toBe("Message to planner");
  // The thread between agents targets the planner's session, which replied in it.
  expect(threadRow(record("0b32853d"), names).kind).toBe("Message to Planner (threads)");
});

test("a row gives the agent a message's root targets apart from its kind's words, and none for any other record", () => {
  expect(threadRow(record("ded250ff"), names).agent).toBe("planner");
  expect(threadRow(record("0b32853d"), names).agent).toBe("Planner (threads)");
  expect(threadRow(record("9cec72c0"), names).agent).toBeUndefined();
  expect(threadRow(record("514264e2"), names).agent).toBeUndefined();
  expect(threadRow(record("98a93a5d"), names).agent).toBeUndefined();
});

test("a row names each author of its record once, in the order of their first write, and the Legion daemon by its words and its project", () => {
  expect(threadRow(record("641167d9"), names).people).toEqual([
    "alice",
    "Planner (threads)",
    "Legion daemon · P45649706",
  ]);
  expect(threadRow(record("ded250ff"), names).people).toEqual(["alice", "Planner (threads)"]);
  // The planner asked, the reader answered, then each replied.
  expect(threadRow(record("514264e2"), names).people).toEqual(["Planner (threads)", "alice"]);
});

test("a row of a record that a quoting reply begins names only that record's authors", () => {
  expect(threadRow(record("94b4981a"), names).people).toEqual([
    "Planner (threads)",
    "Reviewer (threads)",
  ]);
  expect(threadRow(record("e16887a3"), names).people).toEqual(["alice", "bob"]);
});

test("a row's last activity is its own record's", () => {
  const post = record("e16887a3");
  const quoting = record("94b4981a");
  expect(threadRow(post, names).activity).toBe(post.replies[0]?.created_at ?? "");
  expect(threadRow(quoting, names).activity).toBe(quoting.replies[0]?.created_at ?? "");
});
