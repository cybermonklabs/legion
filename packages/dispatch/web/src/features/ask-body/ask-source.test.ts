import { expect, test } from "bun:test";

import type { Ask } from "../../api/types";
import { type AskSourceCase, type AskSourceLine, askSource, askSourceLine } from "./ask-source";

// dispatch://INFRA-7682/spec#b-ask-source: how an open ask's person was reached, from the step
// the server names (`waiting_on_source`) and who handed the ask on (`asked_of_by`), one row of the
// plan's state table each. `AskHandOn.test.tsx` draws the same rows on the card, and
// `inbox/Inbox.ask-source.test.tsx` on the Inbox row.

const AT = "2026-12-01T09:30:00Z";

/** The fields the case is read from, as a row of the table sets them. */
type Fields = Pick<Ask, "asked_of" | "asked_of_at" | "asked_of_by" | "waiting_on_source">;

const rows: readonly (readonly [string, Fields, AskSourceCase, AskSourceLine | null])[] = [
  [
    "named on the ask",
    { asked_of: "bob", asked_of_at: null, asked_of_by: null, waiting_on_source: "asked_of" },
    "named",
    { at: null, by: null, words: "Named on the ask" },
  ],
  [
    "handed on",
    { asked_of: "bob", asked_of_at: AT, asked_of_by: "alice", waiting_on_source: "asked_of" },
    "handed_on",
    { at: AT, by: "alice", words: "Handed on by" },
  ],
  [
    "handed back to the issue's assignee",
    { asked_of: null, asked_of_at: AT, asked_of_by: "bob", waiting_on_source: "assignee" },
    "handed_back",
    { at: AT, by: "bob", words: "Handed back to the issue's assignee by" },
  ],
  [
    "reached as the issue's assignee",
    { asked_of: null, asked_of_at: null, asked_of_by: null, waiting_on_source: "assignee" },
    "assignee",
    { at: null, by: null, words: "Reached as the issue's assignee" },
  ],
  [
    "reached as the project's default assignee",
    { asked_of: null, asked_of_at: null, asked_of_by: null, waiting_on_source: "default_assignee" },
    "default_assignee",
    { at: null, by: null, words: "Reached as the project's default assignee" },
  ],
  [
    "reached as the project's default assignee after a hand-back",
    { asked_of: null, asked_of_at: AT, asked_of_by: "bob", waiting_on_source: "default_assignee" },
    "default_assignee",
    { at: null, by: null, words: "Reached as the project's default assignee" },
  ],
  [
    "reached by no step",
    { asked_of: null, asked_of_at: null, asked_of_by: null, waiting_on_source: "none" },
    "none",
    null,
  ],
  [
    "an older server, handed on",
    { asked_of: "bob", asked_of_at: AT, asked_of_by: "alice", waiting_on_source: undefined },
    "unknown",
    { at: AT, by: "alice", words: "handed on by" },
  ],
  [
    "an older server, handed on by nobody",
    { asked_of: null, asked_of_at: null, asked_of_by: null, waiting_on_source: undefined },
    "unknown",
    null,
  ],
];

test.each(rows)("%s: the case and the words after the badge", (_name, fields, kind, line) => {
  expect(askSource(fields)).toBe(kind);
  expect(askSourceLine(fields)).toEqual(line);
});

// A step this build does not know - one a later server names - reads as no step named, so the
// card draws what it draws for a server that names none.
test("a step this build does not know reads as an older server's ask", () => {
  const later = {
    asked_of: "bob",
    asked_of_at: AT,
    asked_of_by: "alice",
    waiting_on_source: "a later step",
  } as unknown as Fields;
  expect(askSource(later)).toBe("unknown");
  expect(askSourceLine(later)).toEqual({ at: AT, by: "alice", words: "handed on by" });
});

// Today's line under the badge names who handed the ask on only with when they did; an older
// server's ask keeps that rule, and the five cases name who handed it on with or without the time.
test("an older server's hand-on draws no line without its time, and a hand-on of this server draws one", () => {
  const older: Fields = {
    asked_of: "bob",
    asked_of_at: null,
    asked_of_by: "alice",
    waiting_on_source: undefined,
  };
  expect(askSourceLine(older)).toBe(null);
  expect(askSourceLine({ ...older, waiting_on_source: "asked_of" })).toEqual({
    at: null,
    by: "alice",
    words: "Handed on by",
  });
});
