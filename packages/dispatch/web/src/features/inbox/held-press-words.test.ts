import { expect, test } from "bun:test";

import { type HeldItem, heldPressWords } from "./held-press-words";

const one: HeldItem = {
  changes: false,
  documents: [{ name: "spec.md", version: 2 }],
  kind: "request",
};
const two: HeldItem = {
  changes: false,
  documents: [
    { name: "spec.md", version: 2 },
    { name: "plan.md", version: 3 },
  ],
  kind: "request",
};
const none: HeldItem = { changes: false, documents: [], kind: "question" };

test.each([
  [
    "Approve on an item that just appeared",
    { action: "approve", because: "came" },
    one,
    "Not approved: this appeared just as you pressed. Press again.",
  ],
  [
    "Approve as a new version of its one document is drawn",
    { action: "approve", because: "version" },
    one,
    "Not approved: spec.md is now version 2. Press again to approve it.",
  ],
  [
    "Approve as a new version of one of its documents is drawn",
    { action: "approve", because: "version" },
    two,
    "Not approved: a document has a new version. Press again to approve.",
  ],
  [
    "Send request for changes as a new version is drawn",
    { action: "answer", because: "version" },
    { ...one, changes: true },
    "Not sent: spec.md is now version 2. Press again to request changes.",
  ],
  [
    "Send request for changes as a new version of one of its documents is drawn",
    { action: "answer", because: "version" },
    { ...two, changes: true },
    "Not sent: a document has a new version. Press again to request changes.",
  ],
  [
    "Answer on a question that just appeared",
    { action: "answer", because: "came" },
    none,
    "Not sent: this appeared just as you pressed. Press again.",
  ],
  [
    "Reply on a question that just appeared",
    { action: "reply", because: "came" },
    none,
    "Not sent: this appeared just as you pressed. Press again.",
  ],
  [
    "Answer on a question edited as it was pressed",
    { action: "answer", because: "edited" },
    none,
    "Not sent: the question was edited just as you pressed. Press again to send.",
  ],
  [
    "Send request for changes on a request edited as it was pressed",
    { action: "answer", because: "edited" },
    { ...one, changes: true },
    "Not sent: the request was edited just as you pressed. Press again to request changes.",
  ],
] as const)("%s", (_, held, item, words) => {
  expect(heldPressWords({ ...held, item: "ask" }, item)).toBe(words);
});

test("no held press, no words", () => {
  expect(heldPressWords(undefined, none)).toBeNull();
});
