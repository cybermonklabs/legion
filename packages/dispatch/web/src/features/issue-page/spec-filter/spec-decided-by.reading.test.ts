import { beforeAll, expect, test } from "bun:test";

import type { DisplayTree } from "../../../api/types";
import {
  forgetStoredTextReader,
  loadStoredTextReader,
  storedTextParses,
} from "../../refs/display-reading";
import { issueTree } from "../decisions-filter/decisions-fixtures";
import type { TreeNode } from "../issue-tree";
import {
  answeredAsk,
  bodyOf,
  decision,
  decisionNode,
  shaped,
  statement,
  statementRef,
} from "./spec-fixtures";

/**
 * How the Spec filter reads the stored texts it quotes (R5, R9, R21): from the reading the read
 * sent of each, with no parse, and from the stored-text reader's reading of one it sent none of,
 * counted under the Spec filter's own surface (`spec-decided-by`).
 */

// A quote and a label are read from a node's stored text where it carries no reading of it, by
// the stored-text reader, which loads lazily; the rows run in random order, so the file loads it
// before its first row, whichever row that is.
beforeAll(async () => {
  await loadStoredTextReader();
});

/** The server's reading of a text of one paragraph, holding `runs`. */
function paragraphReading(...runs: readonly DisplayTree[]): DisplayTree {
  return { content: [{ content: [...runs], type: "paragraph" }], type: "doc" };
}

/** `ask` carrying the server's reading of its question, so reading the question parses nothing. */
function readQuestion(ask: TreeNode): TreeNode {
  return { ...ask, tree: paragraphReading({ text: ask.text, type: "text" }) };
}

/** `ask` with `fields` on its answer: the server's readings of its text and of its labels. */
function answeredWith(ask: TreeNode, fields: Partial<NonNullable<TreeNode["answer"]>>): TreeNode {
  if (ask.answer === undefined) throw new Error("the ask holds no answer");
  return { ...ask, answer: { ...ask.answer, ...fields } };
}

/** A person's decision of the answer to `ask-1`, which shaped the statement `r1`. */
const ANSWERED = [
  decision({
    asks: ["ask-1"],
    block_id: "d1",
    kind: "person",
    links: [shaped(statementRef("r1"))],
  }),
];

// R5 and R9: an answer the read sent no reading of is quoted from the stored-text reader's
// reading of it, which loads lazily. Until it has loaded the quote is not read yet, and the view
// draws none: never the options the person chose, which stand in only for an answer that holds
// no words.
test("an answer with no reading is quoted once the stored-text reader has loaded, never by its labels before it", async () => {
  forgetStoredTextReader();
  const tree = issueTree([
    answeredAsk("ask-1", { selected: ["Changes needed"], text: "**Yes**, keep it. Then more." }),
    statement("r1"),
  ]);
  try {
    const before = bodyOf(tree, ANSWERED)[0]?.runs[0]?.decision;
    expect(before?.quote, "the quote was drawn before its answer was read").toBeUndefined();
    expect(before?.chip).toBeUndefined();
    await loadStoredTextReader();
    expect(bodyOf(tree, ANSWERED)[0]?.runs[0]?.decision?.quote).toBe("Yes, keep it.");
  } finally {
    await loadStoredTextReader();
  }
});

// R5: an answer the read sent a reading of is quoted from that reading, and its stored text is
// parsed by nobody. The reading's words here are not those of the stored text, so the quote says
// which it was read from.
test("an answer's own reading quotes it with no parse", () => {
  const ask = answeredWith(readQuestion(answeredAsk("ask-1", { text: "**Yes**, keep it." })), {
    textTree: paragraphReading({ text: "Yes, keep it as the server read it.", type: "text" }),
  });
  const before = storedTextParses();
  const made = bodyOf(issueTree([ask, statement("r1")]), ANSWERED)[0]?.runs[0]?.decision;
  expect(made?.quote).toBe("Yes, keep it as the server read it.");
  expect(storedTextParses() - before).toBe(0);
});

// R5 and R21: an answer that holds no words is quoted by the option the person chose, and an
// option's label is markdown like any stored text, whose marks are no word of it: it is read from
// the server's reading of the label, and where the read sent none, from the stored-text reader's.
test("an answer with no prose is quoted by its chosen label's reading", () => {
  const label = "The **brass** sextant";
  const labelReading = paragraphReading(
    { text: "The ", type: "text" },
    { marks: [{ type: "strong" }], text: "brass", type: "text" },
    { text: " sextant", type: "text" }
  );
  const asked = readQuestion(answeredAsk("ask-1", { selected: [label], text: "" }));
  const before = storedTextParses("spec-decided-by");
  const read = bodyOf(
    issueTree([answeredWith(asked, { selectedTrees: [labelReading] }), statement("r1")]),
    ANSWERED
  )[0]?.runs[0]?.decision;
  expect(read?.quote).toBe("The brass sextant");
  expect(storedTextParses("spec-decided-by") - before, "a label read with its reading").toBe(0);
  const unread = bodyOf(issueTree([asked, statement("r1")]), ANSWERED)[0]?.runs[0]?.decision;
  expect(unread?.quote).toBe("The brass sextant");
  expect(storedTextParses("spec-decided-by") - before, "a label read with no reading").toBe(1);
});

// R5: an answer of two chosen options reads each label once, however many times the filter reads
// the tree. The reading module remembers one reading for each holder (`storedTextReading`), so
// each label is remembered under a holder of its own: two labels under one holder each replace
// the other's reading, and every pass of the filter parses both again.
test("two chosen labels with no readings are each parsed once over two passes of the filter", () => {
  const tree = issueTree([
    readQuestion(
      answeredAsk("ask-1", {
        selected: ["The **brass** sextant", "The *steel* compass"],
        text: "",
      })
    ),
    statement("r1"),
  ]);
  const before = storedTextParses("spec-decided-by");
  const first = bodyOf(tree, ANSWERED)[0]?.runs[0]?.decision;
  const second = bodyOf(tree, ANSWERED)[0]?.runs[0]?.decision;
  expect(first?.chose).toEqual(["The brass sextant", "The steel compass"]);
  expect(second?.chose).toEqual(["The brass sextant", "The steel compass"]);
  expect(storedTextParses("spec-decided-by") - before).toBe(2);
});

// The stored-text reader counts each parse under the view that asked for it: the Spec filter's
// quote of an agent's decision with no reading is the Spec filter's parse, and none of the
// Contents list's, though both read a node's line by the same rule (`lineWordsRaw`).
test("an agent decision's quote with no reading counts its parse under spec-decided-by and none under issue-contents", () => {
  const text = "Keep **the** model pure.";
  const contents = storedTextParses("issue-contents");
  const decided = storedTextParses("spec-decided-by");
  const groups = bodyOf(issueTree([statement("r1"), decisionNode("d1", { text })]), [
    decision({ block_id: "d1", kind: "agent", links: [shaped(statementRef("r1"))], text }),
  ]);
  expect(groups[0]?.runs[0]?.decision?.quote).toBe("Keep the model pure.");
  expect(storedTextParses("spec-decided-by") - decided).toBe(1);
  expect(storedTextParses("issue-contents") - contents).toBe(0);
});
