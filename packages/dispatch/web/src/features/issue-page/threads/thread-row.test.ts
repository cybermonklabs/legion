import { expect, test } from "bun:test";

import type { Actor } from "../../../api/types";
import { fixtureRecord as record } from "./thread-fixtures";
import { threadRow } from "./thread-row";

// The pages the server answered at the stack base (fixtures/README.md), on the project whose
// Legion daemon replied in the reader's remark.
const PROJECT = "PDFD720CB";

/** The page's name of an author stands here as the session's title, else the actor's id. */
const names = {
  author: (actor: Actor) => actor.origin?.session_title ?? actor.id,
  project: PROJECT,
};

// Every message is the comment with its id, so a carried message's row reads as the comment it is.
test("a row names its record's kind in the page's words", () => {
  expect(threadRow(record("59ab65ed"), names).kind).toBe("Question");
  expect(threadRow(record("b5979723"), names).kind).toBe("Comment");
  expect(threadRow(record("c1d04870"), names).kind).toBe("Comment on text");
  expect(threadRow(record("b6099daa"), names).kind).toBe("Comment on text");
  expect(threadRow(record("99945b76"), names).kind).toBe("Comment");
  expect(threadRow(record("b788d337"), names).kind).toBe("Comment on text");
  expect(threadRow(record("2dc5b959"), names).kind).toBe("Comment");
  expect(threadRow(record("a92a5f53"), names).kind).toBe("Comment");
});

test("a row names each author of its record once, in the order of their first write, and the Legion daemon by its words and its project", () => {
  expect(threadRow(record("73914aae"), names).people).toEqual([
    "alice",
    "Planner (threads)",
    "Legion daemon · PDFD720CB",
  ]);
  expect(threadRow(record("2dc5b959"), names).people).toEqual(["alice", "Planner (threads)"]);
  // The planner asked, the reader answered, then each replied.
  expect(threadRow(record("59ab65ed"), names).people).toEqual(["Planner (threads)", "alice"]);
});

test("a row of a record that a quoting reply begins names only that record's authors", () => {
  expect(threadRow(record("b6099daa"), names).people).toEqual([
    "Planner (threads)",
    "Reviewer (threads)",
  ]);
  expect(threadRow(record("18ddeb81"), names).people).toEqual(["alice", "bob"]);
});

test("a row's last activity is its own record's", () => {
  const post = record("18ddeb81");
  const quoting = record("b6099daa");
  expect(threadRow(post, names).activity).toBe(post.replies[0]?.created_at ?? "");
  expect(threadRow(quoting, names).activity).toBe(quoting.replies[0]?.created_at ?? "");
});
