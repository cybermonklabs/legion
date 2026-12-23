import { expect, test } from "bun:test";

import type { Ask } from "../../api/types";
import { askRowAsNew } from "../inbox/PaneDocument";
import { askBlockFooterChoice, askBlockHeaderChoice } from "./ask-block-footer";
import type { AskBlockFacts } from "./typed-block-drawing";

const openAsk: Ask = {
  anchor: null,
  answer: null,
  author: { id: "alice", kind: "user" },
  artifact_id: null,
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  block_artifact: { id: "artifact-1", primary: true, slug: "spec" },
  block_id: "b-1",
  created_at: "2026-11-16T08:00:00Z",
  edited_at: null,
  id: "ask-1",
  issue_key: "CORE-1",
  kind: "question",
  multiple: false,
  opened_event_id: 1,
  options: [{ label: "Ship" }, { label: "Hold" }],
  question: "Should we ship?",
  state: "open",
  urgency: "med",
};

const resolvedAsk: Ask = { ...openAsk, state: "resolved" };

function facts(overrides: Partial<AskBlockFacts> = {}): AskBlockFacts {
  return {
    answerText: "",
    answeredAt: undefined,
    answeredBy: "",
    blockId: "b-1",
    copiedFrom: undefined,
    malformedReason: undefined,
    multiple: false,
    options: [],
    question: "Should we ship?",
    selected: [],
    state: "open",
    urgency: "med",
    ...overrides,
  };
}

const COPY = { ask: "ask-9", document: "dispatch://CORE-1/spec" };

test.each([
  {
    expected: { kind: "malformed", reason: "The question is empty." },
    input: { ask: openAsk, readOnly: false, rowResolution: false },
    name: "a malformed block, whatever its ask",
    state: "open",
    malformedReason: "The question is empty.",
  },
  {
    expected: { ask: openAsk, kind: "card" },
    input: { ask: openAsk, readOnly: false, rowResolution: false },
    name: "a writable block with its ask",
    state: "open",
    malformedReason: undefined,
  },
  {
    expected: { kind: "record" },
    input: { ask: undefined, readOnly: false, rowResolution: false },
    name: "a writable block the server has not indexed",
    state: "open",
    malformedReason: undefined,
  },
  {
    expected: { kind: "record" },
    input: { ask: openAsk, readOnly: true, rowResolution: false },
    name: "a read-only block",
    state: "open",
    malformedReason: undefined,
  },
  {
    expected: { ask: resolvedAsk, kind: "resolution" },
    input: { ask: resolvedAsk, readOnly: true, rowResolution: true },
    name: "a closed owner's resolved block over its resolved row",
    state: "resolved",
    malformedReason: undefined,
  },
  {
    expected: { kind: "record" },
    input: { ask: resolvedAsk, readOnly: true, rowResolution: false },
    name: "a version's resolved block",
    state: "resolved",
    malformedReason: undefined,
  },
  {
    expected: { kind: "record" },
    input: { ask: resolvedAsk, readOnly: true, rowResolution: true },
    name: "a closed owner's block still reading open over a resolved row",
    state: "open",
    malformedReason: undefined,
  },
  {
    expected: { kind: "record" },
    input: { ask: openAsk, readOnly: true, rowResolution: true },
    name: "a closed owner's resolved block over an open row",
    state: "resolved",
    malformedReason: undefined,
  },
] as const)("the footer of $name", ({ expected, input, malformedReason, state }) => {
  expect(askBlockFooterChoice({ ...input, facts: facts({ malformedReason, state }) })).toEqual(
    expected
  );
});

test("the header names who answered where the footer draws no card", () => {
  const answered = facts({
    answeredAt: "2026-11-16T09:00:00Z",
    answeredBy: "bob",
    state: "answered",
  });
  expect(askBlockHeaderChoice({ kind: "record" }, answered, openAsk)).toEqual({
    answered: { at: "2026-11-16T09:00:00Z", by: "bob" },
    carded: false,
    copiedFrom: undefined,
    malformedReason: undefined,
  });
  expect(askBlockHeaderChoice({ ask: openAsk, kind: "card" }, answered, openAsk)).toEqual({
    answered: undefined,
    carded: true,
    copiedFrom: undefined,
    malformedReason: undefined,
  });
});

test("the header of a malformed block carries its reason and who answered it", () => {
  const malformed = facts({
    answeredAt: undefined,
    answeredBy: "bob",
    copiedFrom: COPY,
    malformedReason: "An option is empty.",
    state: "answered",
  });
  expect(
    askBlockHeaderChoice({ kind: "malformed", reason: "An option is empty." }, malformed, undefined)
  ).toEqual({
    answered: { at: undefined, by: "bob" },
    carded: false,
    copiedFrom: undefined,
    malformedReason: "An option is empty.",
  });
});

test("the header names a copy's source only for a block with no ask of its own", () => {
  const copy = facts({ copiedFrom: COPY });
  expect(askBlockHeaderChoice({ kind: "record" }, copy, undefined).copiedFrom).toEqual(COPY);
  expect(askBlockHeaderChoice({ kind: "record" }, copy, openAsk).copiedFrom).toBeUndefined();
  expect(
    askBlockHeaderChoice({ ask: resolvedAsk, kind: "resolution" }, copy, resolvedAsk).carded
  ).toBe(true);
});

test("a list row is as new as a read of the same ask only where no write the read holds is missing from it", () => {
  const read: Ask = {
    ...openAsk,
    asked_of_at: "2026-11-16T09:00:00Z",
    edited_at: "2026-11-16T09:00:00Z",
    revision: 2,
  };
  expect(askRowAsNew(read, read)).toBe(true);
  // A reply moves none of these: the row whose turn it moved is as new as the read.
  expect(askRowAsNew({ ...read, waiting_on: "agent" }, read)).toBe(true);
  expect(askRowAsNew({ ...read, revision: 3, edited_at: "2026-11-16T10:00:00Z" }, read)).toBe(true);
  for (const older of [
    { ...read, revision: 1 },
    { ...read, revision: undefined },
    { ...read, edited_at: "2026-11-16T08:30:00Z" },
    { ...read, edited_at: null },
    { ...read, asked_of_at: "2026-11-16T08:30:00Z" },
    { ...read, asked_of_at: null },
  ] satisfies Ask[]) {
    expect(askRowAsNew(older, read)).toBe(false);
  }
  const answered: Ask = { ...read, state: "answered" };
  expect(askRowAsNew(read, answered)).toBe(false);
  expect(askRowAsNew(answered, read)).toBe(true);
  expect(askRowAsNew(answered, { ...read, state: "resolved" })).toBe(false);
});

test("a list row less than a millisecond older than a read of the same ask is not as new", () => {
  const read: Ask = {
    ...openAsk,
    asked_of_at: "2026-11-16T09:00:00.000900Z",
    edited_at: "2026-11-16T09:00:00.000900Z",
    revision: 2,
  };
  // Half a millisecond earlier, in the one millisecond `Date.parse` reads both times as.
  const earlier = "2026-11-16T09:00:00.000400Z";
  expect(askRowAsNew({ ...read, edited_at: earlier }, read)).toBe(false);
  expect(askRowAsNew({ ...read, asked_of_at: earlier }, read)).toBe(false);
});
