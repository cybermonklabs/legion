import { expect, test } from "bun:test";

import type { Actor } from "../../../api/types";
import { fixtureRecord as record } from "./thread-fixtures";
import { threadRow } from "./thread-row";

// The pages the server answered at the head the fixtures' README names (fixtures/README.md), on the project whose
// Legion daemon replied in the reader's remark.
const PROJECT = "PC361E948";

/** The page's name of an author stands here as the session's title, else the actor's id. */
const names = {
  author: (actor: Actor) => actor.origin?.session_title ?? actor.id,
  project: PROJECT,
};

test("a row names its record's kind in the page's words", () => {
  expect(threadRow(record("e9f454f3"), names).kind).toBe("Question");
  expect(threadRow(record("8e1d420b"), names).kind).toBe("Comment");
  expect(threadRow(record("173f824f"), names).kind).toBe("Comment on text");
  expect(threadRow(record("b76c1500"), names).kind).toBe("Comment on text");
  expect(threadRow(record("9b02baa3"), names).kind).toBe("Message");
  expect(threadRow(record("c09d23a1"), names).kind).toBe("Message");
});

test("a message whose root targets an agent names that agent: a role by its token, a session as the row names its author", () => {
  expect(threadRow(record("79f8934f"), names).kind).toBe("Message to planner");
  // The thread between agents targets the planner's session, which replied in it.
  expect(threadRow(record("3836d461"), names).kind).toBe("Message to Planner (threads)");
});

test("a row gives the agent a message's root targets apart from its kind's words, and none for any other record", () => {
  expect(threadRow(record("79f8934f"), names).agent).toBe("planner");
  expect(threadRow(record("3836d461"), names).agent).toBe("Planner (threads)");
  expect(threadRow(record("9b02baa3"), names).agent).toBeUndefined();
  expect(threadRow(record("e9f454f3"), names).agent).toBeUndefined();
  expect(threadRow(record("8e1d420b"), names).agent).toBeUndefined();
});

test("a row names each author of its record once, in the order of their first write, and the Legion daemon by its words and its project", () => {
  expect(threadRow(record("d4810ebe"), names).people).toEqual([
    "alice",
    "Planner (threads)",
    "Legion daemon · PC361E948",
  ]);
  expect(threadRow(record("79f8934f"), names).people).toEqual(["alice", "Planner (threads)"]);
  // The planner asked, the reader answered, then each replied.
  expect(threadRow(record("e9f454f3"), names).people).toEqual(["Planner (threads)", "alice"]);
});

test("a row of a record that a quoting reply begins names only that record's authors", () => {
  expect(threadRow(record("b76c1500"), names).people).toEqual([
    "Planner (threads)",
    "Reviewer (threads)",
  ]);
  expect(threadRow(record("9bffbaf4"), names).people).toEqual(["alice", "bob"]);
});

test("a row's last activity is its own record's", () => {
  const post = record("9bffbaf4");
  const quoting = record("b76c1500");
  expect(threadRow(post, names).activity).toBe(post.replies[0]?.created_at ?? "");
  expect(threadRow(quoting, names).activity).toBe(quoting.replies[0]?.created_at ?? "");
});
