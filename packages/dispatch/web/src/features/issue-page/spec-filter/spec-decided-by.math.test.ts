import { expect, test } from "bun:test";

import {
  READING_MATH_LINE,
  READING_MATH_LINE_WORDS,
  READING_MATH_SOURCES,
  READING_MATH_TEXT,
  READING_MATH_TEXT_TREE,
  READING_MATH_TREE,
} from "../../../__tests__/reading-math";
import type { Decision, DisplayTree } from "../../../api/types";
import { KEY } from "../../decision-card/decision-fixture";
import { issueTree, READER } from "../decisions-filter/decisions-fixtures";
import type { TreeNode } from "../issue-tree";
import { presetView } from "../presets";
import { lineNamesOf } from "../projection-fixture";
import { treeContext } from "../target-naming";
import { specDecidedBy } from "./spec-decided-by";
import {
  answeredAsk,
  decision,
  decisionNode,
  decisionsRead,
  issueDetails,
  shaped,
  statement,
  statementRef,
} from "./spec-fixtures";

const { nodeIdOf } = treeContext({ issue: issueDetails() });

function decisionsOf(root: TreeNode, made: readonly Decision[]) {
  return specDecidedBy({
    asksHeld: true,
    checks: [],
    decisions: decisionsRead(made),
    lineNames: lineNamesOf(KEY),
    nodeIdOf,
    reader: READER,
    root,
    view: presetView(root, "spec", "").root,
  }).groups.flatMap((group) => group.runs.flatMap((run) => (run.decision ? [run.decision] : [])));
}

test("spec-decision-line: an agent's quote holds its first paragraph's inline source and no later blocks", () => {
  for (const [tree, expected] of [
    [READING_MATH_TREE, READING_MATH_LINE_WORDS],
    [READING_MATH_TEXT_TREE, READING_MATH_LINE],
  ] as const) {
    const root = issueTree([
      statement("r1"),
      decisionNode("d1", { text: READING_MATH_TEXT, tree }),
    ]);
    const made = decisionsOf(root, [
      decision({
        block_id: "d1",
        kind: "agent",
        links: [shaped(statementRef("r1"))],
        text: READING_MATH_TEXT,
        text_tree: tree,
      }),
    ]);
    expect(made.map(({ chip, quote }) => ({ chip, quote }))).toEqual([
      { chip: expected, quote: expected },
    ]);
  }
});

test("spec-decision-line: a formula-free answer keeps the page's reading of markup inside a bare URL", () => {
  const text = "Use https://example.com/a*b*c today.";
  const textTree: DisplayTree = {
    content: [
      {
        content: [
          { text: "Use ", type: "text" },
          {
            marks: [{ attrs: { href: "https://example.com/a*b*c" }, type: "link" }],
            text: "https://example.com/a*b*c",
            type: "text",
          },
          { text: " today.", type: "text" },
        ],
        type: "paragraph",
      },
    ],
    type: "doc",
  };
  const base = answeredAsk("ask-1", { text });
  if (base.answer === undefined) throw new Error("the fixture holds the person's answer");
  const ask: TreeNode = { ...base, answer: { ...base.answer, textTree } };
  const made = decisionsOf(issueTree([ask, statement("r1")]), [
    decision({
      asks: ["ask-1"],
      block_id: "d1",
      kind: "person",
      links: [shaped(statementRef("r1"))],
    }),
  ]);
  expect(made.map(({ quote }) => quote)).toEqual(["Use https://example.com/abc today."]);
});

test("spec-decision-line: a person's answer uses its stored math tree rather than its dollars", () => {
  for (const [textTree, expected] of [
    [READING_MATH_TREE, READING_MATH_LINE_WORDS],
    [READING_MATH_TEXT_TREE, READING_MATH_LINE],
    [undefined, READING_MATH_LINE],
  ] as const) {
    const base = answeredAsk("ask-1", { text: READING_MATH_TEXT });
    if (base.answer === undefined) throw new Error("the fixture holds the person's answer");
    const ask: TreeNode = {
      ...base,
      answer: {
        ...base.answer,
        ...(textTree === undefined ? {} : { textTree }),
      },
      text: READING_MATH_TEXT,
      tree: textTree ?? READING_MATH_TEXT_TREE,
    };
    const made = decisionsOf(issueTree([ask, statement("r1")]), [
      decision({
        asks: ["ask-1"],
        block_id: "d1",
        kind: "person",
        links: [shaped(statementRef("r1"))],
      }),
    ]);
    expect(
      made.map(({ chip, question, quote, whole }) => ({ chip, question, quote, whole }))
    ).toEqual([{ chip: expected, question: expected, quote: expected, whole: READING_MATH_TEXT }]);
  }
});

test("spec-decision-line: a block-opening answer quotes its whole formula source and cuts its chip to 32 characters", () => {
  const written = READING_MATH_TEXT.split("\n\n");
  const [fraction, equation] = READING_MATH_SOURCES["display-formula"];
  const [fence] = READING_MATH_SOURCES["math-fence"];
  for (const [at, source, chip] of [
    [1, fraction, fraction],
    [2, equation, "\\begin{equation}x=y\\end{equatio…"],
    [3, fence, fence],
  ] as const) {
    const text = written[at] ?? "";
    const tree: DisplayTree = {
      content: [READING_MATH_TREE.content[at]],
      type: READING_MATH_TREE.type,
    };
    const base = answeredAsk("ask-1", { text });
    if (base.answer === undefined) throw new Error("the fixture holds the person's answer");
    const ask: TreeNode = {
      ...base,
      answer: { ...base.answer, textTree: tree },
      text,
      tree,
    };
    const made = decisionsOf(issueTree([ask, statement("r1")]), [
      decision({
        asks: ["ask-1"],
        block_id: "d1",
        kind: "person",
        links: [shaped(statementRef("r1"))],
      }),
    ]);
    expect(made.map(({ chip, question, quote }) => ({ chip, question, quote }))).toEqual([
      { chip, question: source, quote: source },
    ]);
  }
});
