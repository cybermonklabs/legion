import { expect, test } from "bun:test";
import { addCardMark, mark, personInputUuid, readCardMark } from "./card-correlation";
import type { HandledIdentity } from "./identity";

const identity: HandledIdentity = {
  sessionId: "recipient",
  source: "agent",
  eventId: "mail-a",
  sender: "sender",
  words: "exact words",
};

test("card marks follow source-bound identity rather than incidental envelope fields", () => {
  const original = mark(identity, "secret-a");
  expect(original).toMatch(/^[0-9a-f]{64}$/);
  expect(mark({ ...identity, sourceEventId: "unused" }, "secret-a")).toBe(original);
  for (const changed of [
    { ...identity, source: "dispatch" },
    { ...identity, sessionId: "other" },
    { ...identity, sender: "other" },
    { ...identity, words: "exact words " },
    { ...identity, eventId: "mail-b" },
  ])
    expect(mark(changed, "secret-a")).not.toBe(original);
  expect(mark(identity, "secret-b")).not.toBe(original);
  expect(() => mark({ ...identity, words: undefined }, "secret-a")).toThrow();
});

test("card marks are one root field and quoted or nested cards do not supply marks", () => {
  const card = "envoy:\n  id: mail-a\n  message: words\n\nReply here.";
  const marked = addCardMark(card, "a".repeat(64));
  expect(readCardMark(marked)).toBe("a".repeat(64));
  expect(addCardMark(marked, "b".repeat(64)).match(/^ {2}mark:/gm)).toHaveLength(1);
  expect(readCardMark(`quoted:\n  ${marked.replaceAll("\n", "\n  ")}`)).toBeUndefined();
  expect(readCardMark("envoy:\n  message:\n    mark: " + "a".repeat(64))).toBeUndefined();
  expect(readCardMark(marked.replace("  id:", `  mark: ${"b".repeat(64)}\n  id:`))).toBeUndefined();
  expect(() => addCardMark("quoted envoy:\n  id: mail-a", "a".repeat(64))).toThrow();
});

test("person input UUID retains the recipient id attempt and mode tuple", () => {
  const id = "019c0000-0000-7000-8000-000000000002";
  const first = personInputUuid("recipient", id, 1, "aside");
  expect(first).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-8[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/);
  expect(personInputUuid("recipient", id, 1, "aside")).toBe(first);
  expect(personInputUuid("recipient", id, 2, "aside")).not.toBe(first);
  expect(personInputUuid("recipient", id, 1, "steer")).not.toBe(first);
  expect(personInputUuid("other", id, 1, "aside")).not.toBe(first);
  expect(() => personInputUuid("recipient", "not-a-dispatch-id", 1, "aside")).toThrow();
  expect(() => personInputUuid("recipient", id, 0, "aside")).toThrow();
});
