import { expect, test } from "bun:test";

import { graphNode } from "../../__tests__/graph-fixture";
import type { DecisionEntry, DisplayTree } from "../../api/types";
import { fromEntry, textBelowHeading } from "./adapters";
import { decisionRef, KEY } from "./decision-fixture";

/** An entry of the Decisions read (`entries`) for an agent's `decision` block of the spec, whose
 *  `from_ask` and `shaped` the read left out (`null`), whose maker was unsure of it. */
function model(fields: Partial<DecisionEntry> = {}): DecisionEntry {
  return {
    answer: null,
    answer_state: null,
    answered_at: null,
    answered_by: null,
    changed_at: "2026-11-10T12:00:00Z",
    changed_version: 1,
    decided_by: null,
    declined: false,
    declined_note: null,
    document: {
      artifact_id: "doc",
      block: `${KEY}/spec#store`,
      block_id: "store",
      ref: `dispatch://${KEY}/spec`,
    },
    from_ask: null,
    kept: null,
    kept_by: null,
    kept_text_sum: null,
    kind: "agent",
    multiple: null,
    node: { id: `${KEY}/spec#store`, kind: "block" },
    options: null,
    question: null,
    readings: null,
    ref: decisionRef("store"),
    replaced: false,
    resolution: null,
    selected: null,
    shaped: null,
    text: ":::decision{#store}\nThe decision store.\n:::\n",
    text_sha256: "sha256:store",
    uncertainty: "high",
    uncertainty_reason: null,
    urgency: null,
    waiting_review: true,
    ...fields,
  };
}

test("an entry with no decider or reason reads its high uncertainty as unsure and omits author and reason", () => {
  const made = model();
  expect(fromEntry(made)).toEqual({
    asks: [],
    changed_at: made.changed_at,
    heading: "The decision store.",
    kind: "agent",
    links: [],
    replaced: false,
    text: "The decision store.\n",
    uncertainty: "high",
    unsure: true,
    waiting_review: true,
    whole_text: false,
  });
});

test("a Keep names its person by login, and an answered ask is a person's decision", () => {
  const shown = fromEntry(
    model({
      answer: "Use a table.",
      answer_state: "answered",
      answered_at: "2026-11-10T12:00:00Z",
      answered_by: "alice",
      kept_by: "alice",
      kind: "person",
      node: { id: "ask-1", kind: "ask" },
      question: "Where should notices live?",
      ref: `dispatch://${KEY}/ask/ask-1`,
      waiting_review: false,
    })
  );
  expect(shown.kept_by).toEqual({ id: "alice", kind: "user" });
  expect(shown.kind).toBe("person");
  expect(shown.asks).toEqual(["ask-1"]);
  expect(shown.heading).toBe("Where should notices live?");
  expect(shown.text).toBe("Use a table.");
});

test("only a tie to a block is a statement the decision shaped, with the tie's own word for its change", () => {
  const shown = fromEntry(
    model({
      shaped: [
        {
          // The server ordered the two writes by their events and says the text changed after
          // the tie, though the times it read them at say otherwise: the link carries its word.
          changed_since_tie: true,
          created_at: "2026-11-01T00:00:00Z",
          created_version: 1,
          from_block: "store-why",
          stale: true,
          text_changed_at: "2026-10-31T00:00:00Z",
          to: graphNode({
            block_id: "p1",
            changed_at: "2026-11-05T00:00:00Z",
            id: "CORE-1/spec#p1",
            kind: "block",
            ref: "dispatch://CORE-1/spec#b-p1",
            text: "Notices are stored.",
          }),
        },
        {
          changed_since_tie: false,
          created_at: "2026-11-01T00:00:00Z",
          created_version: 1,
          from_block: "store-why",
          stale: false,
          to: graphNode({ id: "CORE-1/spec", kind: "artifact" }),
        },
      ],
    })
  );
  expect(shown.links).toEqual([
    {
      block_id: "p1",
      changed_since_tie: true,
      created_at: "2026-11-01T00:00:00Z",
      ref: "dispatch://CORE-1/spec#b-p1",
      stale: true,
      text: "Notices are stored.",
    },
  ]);
});

/** A block of a reading holding `words` as one text run, as `type` (a heading at level 2). */
function block(type: "heading" | "paragraph", words: string): DisplayTree {
  return {
    ...(type === "heading" ? { attrs: { level: 2 } } : {}),
    content: [{ text: words, type: "text" }],
    type,
  };
}

// S17: a card's host draws a decision's text below its heading by the reading module's choice
// (`storedTextChoice`). A reading whose `content` is an array gives its own blocks, its heading
// left out, and keeps the whole markdown and its extent for its references: the host draws that
// tree and parses nothing. The reading holds words the markdown does not, so a text read from the
// markdown would hold other words.
test("the text below a heading is the reading's own blocks where the reading holds a content array", () => {
  const markdown = "## Keep a log\n\nA log is enough.";
  const reading: DisplayTree = {
    content: [block("heading", "Keep a log"), block("paragraph", "The server's reading.")],
    type: "doc",
  };
  expect(textBelowHeading({ markdown, tree: reading, wholeText: true }, "Keep a log")).toEqual({
    markdown,
    tree: { content: [block("paragraph", "The server's reading.")], type: "doc" },
    wholeText: true,
  });
});

// S17: with no reading, the text is read from its Markdown and split into main's pieces
// (`blocksBelowHeading`): a whole text's one byte order mark is dropped before the split, each
// piece is trimmed as Go trims it, a heading and the plain block that names the decision are left
// out, and the pieces joined are spelled as a piece for the host's parse (`pieceMarkdown`).
test("the text below a heading is its markdown's pieces where it carries no reading", () => {
  expect(
    textBelowHeading(
      { markdown: "\ufeff# Keep a log\n\n  A log is enough.  \n\nUnsure: maybe", wholeText: true },
      "Keep a log"
    )
  ).toEqual({ markdown: "A log is enough.\n\nUnsure: maybe" });
  expect(
    textBelowHeading(
      { markdown: "Keep a log\n\n\ufeffA log is enough.", wholeText: false },
      "Keep a log"
    )
  ).toEqual({ markdown: "\n\ufeffA log is enough." });
});

// S17: a reading with no `content` array holds no blocks and is no reading, so the text below the
// heading is its markdown's pieces, as where the answer carried none, and the host draws no
// heading of the text again.
test("the text below a heading is its markdown's pieces where its reading holds no content array", () => {
  expect(
    textBelowHeading(
      { markdown: "## Keep a log\n\nA log is enough.", tree: { type: "doc" }, wholeText: false },
      "Keep a log"
    )
  ).toEqual({ markdown: "A log is enough." });
});
