import { expect, test } from "bun:test";

import type { Comment } from "../../api/types";
import { IDS, KEY, sampleAsks } from "./tree-fixtures";
import { askAgain, commentAgain } from "./tree-remake";

const PLACE = { after: `dispatch://${KEY}/comment/${IDS.reply2}`, under: `dispatch://${KEY}` };
const RESPONDS = `dispatch://${KEY}/comment/${IDS.post}`;

const ASK = (() => {
  const ask = sampleAsks().find((row) => row.id === IDS.q2);
  if (ask === undefined) throw new Error("the fixture holds no second question");
  return ask;
})();

const POST = {
  anchor: null,
  body: "Read this before the morning run.",
  id: "c-mine",
  mentions: [],
  reply_block: null,
  suggestion: null,
} as unknown as Comment;

test("a question opens again with each field its route takes, and with no option id", () => {
  const ask = {
    ...ASK,
    asked_of: "bob",
    multiple: true,
    options: [
      { description: "Leaves the tree room.", id: "o-1", label: "A narrow column" },
      { description: "", id: "o-2", label: "A quarter of the screen" },
    ],
    urgency: "low" as const,
  };
  expect(askAgain(ask, PLACE, RESPONDS)).toEqual({
    after: PLACE.after,
    asked_of: "bob",
    kind: "question",
    multiple: true,
    options: [
      { description: "Leaves the tree room.", label: "A narrow column" },
      { label: "A quarter of the screen" },
    ],
    question: ASK.question,
    responds_to: RESPONDS,
    under: PLACE.under,
    urgency: "low",
  });
  expect(askAgain(ASK, { under: PLACE.under }, undefined)).toEqual({
    kind: "question",
    multiple: false,
    options: (ASK.options ?? []).map((option) => ({ label: option.label })),
    question: ASK.question,
    under: PLACE.under,
    urgency: "med",
  });
});

test.each([
  ["a mark in a document", { anchor: { artifact_id: "d-1", quote: "the map" } }],
  ["a document it asks about", { question_document: "d-spec" }],
  ["an approval", { approval: { approved: false } }],
  ["the document of an approval", { approval_artifact: { slug: "spec" } }],
  ["a document it stands on", { artifact_id: "d-1" }],
  ["a block it stands on", { block_id: "b-1" }],
])("a question that holds %s cannot be opened again", (_, field) => {
  expect(askAgain({ ...ASK, ...field } as typeof ASK, PLACE, undefined)).toBeUndefined();
});

test("a post is written again with its mentions, their one delivery, who may see it and its place", () => {
  const post = {
    ...POST,
    mentions: [
      { delivery: "btw", session_id: "s-7", target: "session:s-7" },
      { delivery: "btw", session_id: null, target: "role:planner" },
    ],
  } as unknown as Comment;
  expect(commentAgain(post, "author", PLACE, RESPONDS)).toEqual({
    after: PLACE.after,
    body: POST.body,
    delivery: "btw",
    mentions: [{ target: "session:s-7" }, { target: "role:planner" }],
    responds_to: RESPONDS,
    under: PLACE.under,
    visibility: "author",
  });
  expect(commentAgain(POST, "project", { under: PLACE.under }, undefined)).toEqual({
    body: POST.body,
    under: PLACE.under,
  });
});

test("a post whose mentions steer is written again without a delivery, which the route takes as steer", () => {
  const post = {
    ...POST,
    mentions: [{ delivery: "steer", session_id: "s-7", target: "session:s-7" }],
  } as unknown as Comment;
  expect(commentAgain(post, "project", PLACE, undefined)).toEqual({
    ...PLACE,
    body: POST.body,
    mentions: [{ target: "session:s-7" }],
  });
});

test.each([
  ["a mark in a document", { anchor: { artifact_id: "d-1", quote: "the map" } }],
  ["a block it replies to", { reply_block: { block_id: "b-1" } }],
  ["a suggested change", { suggestion: { replace_with: "the list" } }],
  [
    "mentions with two deliveries",
    {
      mentions: [
        { delivery: "btw", session_id: "s-7", target: "session:s-7" },
        { delivery: "aside", session_id: "s-8", target: "session:s-8" },
      ],
    },
  ],
])("a post that holds %s cannot be written again", (_, field) => {
  expect(
    commentAgain({ ...POST, ...field } as unknown as Comment, "project", PLACE, undefined)
  ).toBeUndefined();
});
