import { expect, test } from "bun:test";
import {
  addCardMarks,
  heldByMarks,
  marksOf,
  personInputUuid,
  readCardMarks,
  withoutCardMark,
} from "./card-correlation";
import {
  digestOfWords,
  type HandledIdentity,
  heldAs,
  type PersonIdentity,
  repeats,
} from "./identity";

const identity: HandledIdentity = {
  sessionId: "recipient",
  source: "agent",
  eventId: "mail-a",
  sender: "sender",
  wordsDigest: digestOfWords("exact words"),
};

const CARD = "envoy:\n  id: mail-a\n  message: words\n\nReply here.";
const NEXT_DAY = 24 * 3_600_000;

test("a card's marks follow the names of its message rather than incidental envelope fields", () => {
  const original = marksOf(identity, "secret-a");
  expect(original).toEqual([expect.stringMatching(/^[0-9a-f]{24}$/)]);
  expect(marksOf({ ...identity, sourceEventId: "unused" }, "secret-a")).toEqual(original);
  for (const changed of [
    { ...identity, source: "dispatch" },
    { ...identity, sessionId: "other" },
    { ...identity, sender: "other" },
    { ...identity, wordsDigest: digestOfWords("exact words ") },
    { ...identity, eventId: "mail-b" },
  ])
    expect(marksOf(changed, "secret-a")).not.toEqual(original);
  expect(marksOf(identity, "secret-b")).not.toEqual(original);
  expect(() => addCardMarks(CARD, { ...identity, wordsDigest: undefined }, "secret-a")).toThrow();
});

test("a card holds one mark for each name on one root line, and quoted or nested cards supply none", () => {
  const post: HandledIdentity = {
    sessionId: "recipient",
    source: "dispatch",
    eventId: "post-1",
    dedupeKey: "dispatch:message:1",
    person: {
      resource: "comment",
      direct: true,
      id: "message-1",
      target: "session:recipient",
      mode: "steer",
      attempt: 1,
    },
  };
  const marked = addCardMarks(CARD, post, "secret");
  const marks = readCardMarks(marked);
  expect(marks).toHaveLength(3);
  expect(marks).toEqual(marksOf(post, "secret"));
  expect(addCardMarks(marked, identity, "secret").match(/^ {2}mark:/gm)).toHaveLength(1);
  expect(withoutCardMark(marked)).toBe(CARD);
  expect(readCardMarks(`quoted:\n  ${marked.replaceAll("\n", "\n  ")}`)).toBeUndefined();
  expect(readCardMarks(`envoy:\n  message:\n    mark: ${"a".repeat(24)}`)).toBeUndefined();
  expect(readCardMarks(`envoy:\n  mark: ${"a".repeat(23)}`)).toBeUndefined();
  expect(
    readCardMarks(marked.replace("  id:", `  mark: ${"b".repeat(24)}\n  id:`))
  ).toBeUndefined();
  expect(() => addCardMarks("quoted envoy:\n  id: mail-a", identity, "secret")).toThrow();
});

test("marks are read with the secret that made them", () => {
  const marks = marksOf(identity, "secret-a");
  expect(repeats(heldByMarks(marks, "secret-a", 0), identity, NEXT_DAY)).toBe(true);
  expect(repeats(heldByMarks(marks, "secret-b", 0), identity, NEXT_DAY)).toBe(false);
});

test("a record knows older words of the same attempt as a repeat, and the marks on a line do not", () => {
  const older = {
    sessionId: "recipient",
    source: "dispatch",
    eventId: "older-words",
    dedupeKey: "agent.recipient.post-1:steer",
    person: {
      resource: "comment" as const,
      direct: true as const,
      id: "019c0000-0000-7000-8000-000000000002",
      target: "session:recipient",
      mode: "steer" as const,
      attempt: 1,
    },
  };
  const newer = {
    ...older,
    eventId: "newer-words",
    person: { ...older.person, edited_at: "2026-12-27T12:01:00Z" },
  };
  expect(repeats(heldAs(newer, 0), older, 1)).toBe(true);
  expect(repeats(heldByMarks(marksOf(newer, "secret-a"), "secret-a", 0), older, 1)).toBe(false);
});

test("the input of a person's words has one UUID for each text of each attempt, whatever its mode", () => {
  const person: PersonIdentity = {
    resource: "comment",
    direct: true,
    id: "019c0000-0000-7000-8000-000000000002",
    target: "session:recipient",
    mode: "aside",
    attempt: 1,
  };
  const post = { sessionId: "recipient", source: "dispatch", eventId: "post-1", person };
  const first = personInputUuid(post);
  expect(first).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-8[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/);
  expect(personInputUuid({ ...post, eventId: "post-1-again" })).toBe(first);
  expect(personInputUuid({ ...post, person: { ...person, mode: "steer" } })).toBe(first);
  const corrected = { ...post, person: { ...person, edited_at: "2026-12-27T12:01:00Z" } };
  const inputs = [
    first,
    personInputUuid(corrected),
    personInputUuid({ ...post, person: { ...person, attempt: 2 } }),
    personInputUuid({ ...post, sessionId: "other" }),
    personInputUuid(post, "card"),
    personInputUuid(corrected, "card"),
  ];
  expect(new Set(inputs).size).toBe(inputs.length);
  expect(() => personInputUuid(identity)).toThrow();
});
