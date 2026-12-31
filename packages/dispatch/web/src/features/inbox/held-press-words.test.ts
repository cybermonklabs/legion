import { expect, test } from "bun:test";

import { type HeldItem, heldPressWords } from "./held-press-words";

const request: HeldItem = {
  changes: false,
  documents: [{ name: "spec.md", version: 2 }],
  kind: "request",
};
const question: HeldItem = { changes: false, documents: [], kind: "question" };

test.each([
  [
    "Approve on a request that just appeared",
    { action: "approve", because: "came" },
    request,
    "Not approved: this request appeared just as you pressed. Press again to approve it.",
  ],
  [
    "Approve as a new version is drawn",
    { action: "approve", because: "version" },
    request,
    "Not approved: spec.md changed to version 2 just as you pressed. Press again to approve version 2.",
  ],
  [
    "Send request for changes as a new version is drawn",
    { action: "answer", because: "version" },
    { ...request, changes: true },
    "Not sent: spec.md changed to version 2 just as you pressed. Press again to request changes to version 2.",
  ],
  [
    "Answer on a question that just appeared",
    { action: "answer", because: "came" },
    question,
    "Not sent: this question appeared just as you pressed. Press again to send your answer.",
  ],
  [
    "Reply on a question that just appeared",
    { action: "reply", because: "came" },
    question,
    "Not sent: this question appeared just as you pressed. Press again to send your reply.",
  ],
] as const)("%s", (_, held, item, words) => {
  expect(heldPressWords({ ...held, item: "ask" }, item)).toBe(words);
});

test("no held press, no words", () => {
  expect(heldPressWords(undefined, question)).toBeNull();
});
