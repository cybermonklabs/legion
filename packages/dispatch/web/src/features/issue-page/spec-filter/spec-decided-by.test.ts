import { expect, test } from "bun:test";
import type { Decision } from "@legion/contracts";
import type { CheckV2 } from "@legion/contracts/dispatch-api-v2";
import { renderHook } from "@testing-library/react";
import { KEY } from "../../decision-card/decision-fixture";
import { issueTree, node, READER, READER_ACTOR } from "../decisions-filter/decisions-fixtures";
import { firstSentenceOf } from "../first-line";
import type { TreeNode } from "../issue-tree";
import { CHIP_LIMIT } from "../node-row-chip";
import { type LineNames, useIssueNames } from "../one-line";
import { presetView } from "../presets";
import { lineNamesOf, publishingNames } from "../projection-fixture";
import { SENTENCE_TABLE } from "../sentence-table";
import { treeContext } from "../target-naming";
import {
  check,
  checkNode,
  OTHER_COMMIT,
  result,
} from "../verification-filter/verification-fixtures";
import { type SpecGroup, specDecidedBy } from "./spec-decided-by";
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

const NO_NAMES = lineNamesOf(KEY);

function bodyOf(
  tree: TreeNode,
  made: readonly Decision[] = [],
  reader: string | undefined = READER,
  checks: readonly CheckV2[] = [],
  lineNames: LineNames = NO_NAMES
): readonly SpecGroup[] {
  return specDecidedBy({
    asksHeld: true,
    checks,
    decisions: decisionsRead(made),
    lineNames,
    nodeIdOf,
    reader,
    root: tree,
    view: presetView(tree, "spec", "").root,
  }).groups;
}

test("a first sentence ends at its first sentence end, and holds the whole text where there is none", () => {
  expect(firstSentenceOf("The node types are all. You have to click.")).toBe(
    "The node types are all."
  );
  expect(firstSentenceOf("Does the built page work? Yes.")).toBe("Does the built page work?");
  expect(firstSentenceOf("And I can't even write!  Like, where do I write the text?")).toBe(
    "And I can't even write!"
  );
  expect(firstSentenceOf("No end at all")).toBe("No end at all");
  expect(firstSentenceOf("")).toBe("");
  const long = `${"word ".repeat(30)}end.`;
  expect(firstSentenceOf(`${long} And more.`)).toBe(long);
  expect(firstSentenceOf("One line\nand the next. Then more.")).toBe("One line and the next.");
});

test("one decision stands once beside the run of statements it shaped", () => {
  const groups = bodyOf(issueTree([statement("r1"), statement("r2"), decisionNode("d1")]), [
    decision({
      block_id: "d1",
      kind: "agent",
      links: [shaped(statementRef("r1")), shaped(statementRef("r2"))],
      text: "One read answers every node.",
    }),
  ]);
  expect(groups).toHaveLength(1);
  expect(groups[0]?.runs).toHaveLength(1);
  expect(groups[0]?.runs[0]?.decision?.id).toBe("spec#b-d1");
  expect(groups[0]?.runs[0]?.statements.map((one) => one.node.id)).toEqual([
    "spec#b-r1",
    "spec#b-r2",
  ]);
});

test("a statement another decision shaped opens a run of its own", () => {
  const groups = bodyOf(
    issueTree([
      statement("r1"),
      statement("r2"),
      statement("r3"),
      decisionNode("d1"),
      decisionNode("d2"),
    ]),
    [
      decision({
        block_id: "d1",
        kind: "agent",
        links: [shaped(statementRef("r1")), shaped(statementRef("r3"))],
      }),
      decision({ block_id: "d2", kind: "agent", links: [shaped(statementRef("r2"))] }),
    ]
  );
  expect(
    groups[0]?.runs.map((run) => [
      run.decision?.id,
      run.statements.map((one) => one.node.id).join(" "),
    ])
  ).toEqual([
    ["spec#b-d1", "spec#b-r1"],
    ["spec#b-d2", "spec#b-r2"],
    ["spec#b-d1", "spec#b-r3"],
  ]);
});

test("a person's decision quotes their answer's first sentence, with the question, who and when", () => {
  const ask = answeredAsk("ask-1", {
    selected: ["Changes needed"],
    text: "The node types are all, like, completely so you have to click. And I can't even write.",
  });
  const groups = bodyOf(issueTree([ask, statement("r1")]), [
    decision({
      asks: ["ask-1"],
      block_id: "d1",
      kind: "person",
      links: [shaped(statementRef("r1"))],
    }),
  ]);
  const made = groups[0]?.runs[0]?.decision;
  expect(made?.quote).toBe("The node types are all, like, completely so you have to click.");
  expect(made?.question).toBe("Does the built page work for you?");
  expect(made?.chose).toEqual(["Changes needed"]);
  expect(made?.at).toBe("2026-11-14T09:00:00Z");
  expect(made?.by).toEqual(READER_ACTOR);
  expect(made?.id).toBe("ask-1");
  expect(made?.reference).toBe(`dispatch://${KEY}/ask/ask-1`);
  expect(made?.said).toBe("you");
  expect(made?.type).toBe("ask");
});

test("an answer with no words of its own is quoted by the option the person chose", () => {
  const ask = answeredAsk("ask-1", { selected: ["1024 px"], text: "" });
  const groups = bodyOf(issueTree([ask, statement("r1")]), [
    decision({
      asks: ["ask-1"],
      block_id: "d1",
      kind: "person",
      links: [shaped(statementRef("r1"))],
    }),
  ]);
  expect(groups[0]?.runs[0]?.decision?.quote).toBe("1024 px");
});

test("another person's answer is not drawn as the reader's own words", () => {
  const ask = answeredAsk("ask-1", {
    by: { id: "bob", kind: "user" },
    text: "Keep it at six lines.",
  });
  const groups = bodyOf(issueTree([ask, statement("r1")]), [
    decision({
      asks: ["ask-1"],
      block_id: "d1",
      kind: "person",
      links: [shaped(statementRef("r1"))],
    }),
  ]);
  expect(groups[0]?.runs[0]?.decision?.said).toBe("person");
});

test("an agent's decision is quoted by its own words, with how sure it was and how it stands", () => {
  const text = "One batched read names every address. The page asks the server once for them all.";
  const tree = { content: [{ content: [{ text, type: "text" }], type: "paragraph" }], type: "doc" };
  const source = {
    document: "artifact-spec",
    id: "artifact-spec",
    issue: KEY,
    kind: "artifact",
  } as const;
  const made = node({
    at: "2026-11-13T07:00:00Z",
    author: { id: "session-planner", kind: "agent" },
    id: "spec#b-d1",
    reference: `dispatch://${KEY}/spec#b-d1`,
    source,
    state: "waiting_review",
    text,
    tree,
    type: "decision",
    unsure: true,
    waiting: true,
  });
  const groups = bodyOf(issueTree([statement("r1"), made]), [
    decision({
      block_id: "d1",
      kind: "agent",
      links: [shaped(statementRef("r1"))],
      text,
      text_tree: tree,
      unsure: true,
      waiting_review: true,
    }),
  ]);
  const decided = groups[0]?.runs[0]?.decision;
  expect(decided).toMatchObject({
    at: "2026-11-13T07:00:00Z",
    by: { id: "session-planner", kind: "agent" },
    id: "spec#b-d1",
    quote: "One batched read names every address.",
    said: "agent",
    state: "waiting_review",
    type: "decision",
    unsure: true,
  });
  expect(decided?.words).toEqual({ markdown: text, source, tree });
});

test("an agent's decision is quoted by its first block's line, never its heading run into its words", () => {
  const text = "## Keep it\n\nKeep the model pure. The page reads it.";
  const tree = {
    content: [
      { attrs: { level: 2 }, content: [{ text: "Keep it", type: "text" }], type: "heading" },
      {
        content: [{ text: "Keep the model pure. The page reads it.", type: "text" }],
        type: "paragraph",
      },
    ],
    type: "doc",
  };
  const groups = bodyOf(issueTree([statement("r1"), decisionNode("d1", { text, tree })]), [
    decision({ block_id: "d1", kind: "agent", links: [shaped(statementRef("r1"))], text }),
  ]);
  const quote = groups[0]?.runs[0]?.decision?.quote;
  expect(quote, "the because line runs the decision's heading into its words").not.toContain(
    "Keep it Keep"
  );
  expect(quote).toBe("Keep it");
});

test("a reference named in an agent's quote ends no sentence at its name's label", () => {
  const cited = statementRef("r2");
  const text = `Keep every address, as ${cited} says. Then more follows.`;
  const groups = bodyOf(
    issueTree([statement("r1"), statement("r2"), decisionNode("d1", { text })]),
    [decision({ block_id: "d1", kind: "agent", links: [shaped(statementRef("r1"))], text })],
    READER,
    [],
    lineNamesOf(KEY, { lines: new Map([[cited, "R2. Every address…"]]) })
  );
  expect(groups[0]?.runs[0]?.decision?.quote).toBe(
    "Keep every address, as R2. Every address… says."
  );
});

test("an agent's quote draws a reference the page published no name for as written, never as its short form", () => {
  const gone = "dispatch://OTHER-1/comment/0f8e2c3a-6b1d-4e5f-9a7c-2d3e4f5a6b7c";
  const text = `Keep it as ${gone} says. Then more follows.`;
  const groups = bodyOf(issueTree([statement("r1"), decisionNode("d1", { text })]), [
    decision({ block_id: "d1", kind: "agent", links: [shaped(statementRef("r1"))], text }),
  ]);
  const quote = groups[0]?.runs[0]?.decision?.quote;
  expect(quote).toBe(`Keep it as ${gone} says.`);
  expect(quote).not.toContain("OTHER-1 comment");
});

test("a statement informed by two decisions names the second by its words within 32 characters", () => {
  const cited = statementRef("r2");
  const words = `Name each tie by ${cited} and never by its address. Then say why.`;
  const groups = bodyOf(
    issueTree([
      statement("r1"),
      statement("r2"),
      decisionNode("d1"),
      decisionNode("d2", { text: words }),
    ]),
    [
      decision({ block_id: "d1", kind: "agent", links: [shaped(statementRef("r1"))] }),
      decision({ block_id: "d2", kind: "agent", links: [shaped(statementRef("r1"))], text: words }),
    ],
    READER,
    [],
    lineNamesOf(KEY, { lines: new Map([[cited, "the second statement"]]) })
  );
  const informed = groups[0]?.runs[0]?.statements[0]?.alsoShapedBy ?? [];
  expect(informed.map((one) => one.id)).toEqual(["spec#b-d2"]);
  expect(informed[0]?.quote).toBe(
    "Name each tie by the second statement and never by its address."
  );
  const named = informed[0]?.chip ?? "";
  expect(named).toBe("Name each tie by the second…");
  expect(named.length).toBeLessThanOrEqual(CHIP_LIMIT);
});

test("the name of a decision that informed a statement is cut inside the long name of its reference", () => {
  const cited = statementRef("r2");
  const words = `See ${cited} as the reader reads it.`;
  const groups = bodyOf(
    issueTree([
      statement("r1"),
      statement("r2"),
      decisionNode("d1"),
      decisionNode("d2", { text: words }),
    ]),
    [
      decision({ block_id: "d1", kind: "agent", links: [shaped(statementRef("r1"))] }),
      decision({ block_id: "d2", kind: "agent", links: [shaped(statementRef("r1"))], text: words }),
    ],
    READER,
    [],
    lineNamesOf(KEY, { lines: new Map([[cited, "R2. Every address is drawn by…"]]) })
  );
  const informed = groups[0]?.runs[0]?.statements[0]?.alsoShapedBy[0];
  expect(informed?.quote).toBe("See R2. Every address is drawn by… as the reader reads it.");
  expect(informed?.chip).toBe("See R2. Every address is drawn…");
});

test("the name of a decision that informed a statement ends with one cut mark when the limit falls behind a reference's cut name", () => {
  const cited = statementRef("r2");
  const words = `See ${cited} as the reader reads it.`;
  const groups = bodyOf(
    issueTree([
      statement("r1"),
      statement("r2"),
      decisionNode("d1"),
      decisionNode("d2", { text: words }),
    ]),
    [
      decision({ block_id: "d1", kind: "agent", links: [shaped(statementRef("r1"))] }),
      decision({ block_id: "d2", kind: "agent", links: [shaped(statementRef("r1"))], text: words }),
    ],
    READER,
    [],
    lineNamesOf(KEY, { lines: new Map([[cited, "R2. Every address is drawn…"]]) })
  );
  const informed = groups[0]?.runs[0]?.statements[0]?.alsoShapedBy[0];
  expect(informed?.quote).toBe("See R2. Every address is drawn… as the reader reads it.");
  expect(informed?.chip).toBe("See R2. Every address is drawn…");
});

test("a replaced decision shapes nothing", () => {
  const groups = bodyOf(issueTree([statement("r1")]), [
    decision({
      block_id: "d1",
      kind: "agent",
      links: [shaped(statementRef("r1"))],
      replaced: true,
    }),
  ]);
  expect(groups[0]?.runs[0]?.decision).toBeUndefined();
});

test("a person's decision that waits on the asks read still heads its run, and no decision that only informed a statement takes its place", () => {
  const tree = issueTree([
    statement("r1"),
    statement("r2"),
    decisionNode("d1"),
    decisionNode("d2"),
  ]);
  const { groups } = specDecidedBy({
    asksHeld: false,
    checks: [],
    decisions: decisionsRead([
      decision({
        asks: ["ask-1"],
        block_id: "d1",
        kind: "person",
        links: [shaped(statementRef("r1")), shaped(statementRef("r2"))],
      }),
      decision({ block_id: "d2", kind: "agent", links: [shaped(statementRef("r2"))] }),
    ]),
    lineNames: NO_NAMES,
    nodeIdOf,
    reader: READER,
    root: tree,
    view: presetView(tree, "spec", "").root,
  });
  const runs = groups.flatMap((group) => group.runs);
  const runOf = (block: string) =>
    runs.find((run) => run.statements.some((one) => one.node.id === `spec#b-${block}`));
  expect(
    runOf("r2")?.decision?.id,
    "a decision that only informed statement r2 heads its run while the person's decision waits"
  ).not.toBe("spec#b-d2");
  expect(
    runOf("r2"),
    "statement r2 leaves the run of the person's decision that shaped it and r1"
  ).toBe(runOf("r1"));
});

test("a statement under an answered question carries that answer with no tie", () => {
  const groups = bodyOf(
    issueTree([
      answeredAsk("ask-1", { text: "Put the memo in the pane. Not above the outline." }, [
        statement("r1"),
      ]),
    ])
  );
  expect(groups[0]?.parent).toMatchObject({
    id: "ask-1",
    line: "Does the built page work for you?",
    type: "ask",
  });
  expect(groups[0]?.runs[0]?.decision).toMatchObject({
    id: "ask-1",
    quote: "Put the memo in the pane.",
    said: "you",
    type: "ask",
  });
});

test("a statement no decision shaped stands in a run with no decision", () => {
  const groups = bodyOf(issueTree([statement("r1")]));
  expect(groups[0]?.runs).toHaveLength(1);
  expect(groups[0]?.runs[0]?.decision).toBeUndefined();
  expect(groups[0]?.runs[0]?.statements).toHaveLength(1);
});

test("every other decision that shaped a statement is named after the first", () => {
  const groups = bodyOf(issueTree([statement("r1"), decisionNode("d1"), decisionNode("d2")]), [
    decision({ block_id: "d1", kind: "agent", links: [shaped(statementRef("r1"))] }),
    decision({ block_id: "d2", kind: "agent", links: [shaped(statementRef("r1"))] }),
  ]);
  expect(groups[0]?.runs[0]?.decision?.id).toBe("spec#b-d1");
  expect(groups[0]?.runs[0]?.statements[0]?.alsoShapedBy.map((one) => one.id)).toEqual([
    "spec#b-d2",
  ]);
});

test("a statement under an answered question keeps that answer when a tie names it too", () => {
  const groups = bodyOf(
    issueTree([
      answeredAsk("ask-1", { text: "Put the memo in the pane." }, [statement("r1")]),
      decisionNode("d1"),
    ]),
    [decision({ block_id: "d1", kind: "agent", links: [shaped(statementRef("r1"))] })]
  );
  expect(groups[0]?.runs[0]?.decision).toMatchObject({ id: "ask-1", type: "ask" });
  expect(groups[0]?.runs[0]?.statements[0]?.alsoShapedBy.map((one) => one.id)).toEqual([
    "spec#b-d1",
  ]);
});

test("a person's decision carries their whole answer where it says more than its first sentence", () => {
  const long = "Put the memo in the pane.\n\n  Not above the outline -  ever.";
  const groups = bodyOf(
    issueTree([
      answeredAsk("ask-1", { text: long }, [statement("r1")]),
      answeredAsk("ask-2", { text: "Keep it short." }, [statement("r2")]),
    ])
  );
  expect(groups[0]?.runs[0]?.decision?.whole).toBe(long);
  expect(groups[1]?.runs[0]?.decision?.whole).toBeUndefined();
});

test("a person's answer that cites a block carries its whole text for the focus, though it is one sentence", () => {
  const cited = statementRef("r2");
  const stored = `Keep it as ${cited} says.`;
  const tree = issueTree([
    answeredAsk("ask-1", { text: stored }, [statement("r1")]),
    decisionNode("d1", {
      chips: [{ answered: true, gone: false, reading: { words: "the one-line rule" }, ref: cited }],
    }),
  ]);
  const names = renderHook(() => useIssueNames(KEY), {
    wrapper: publishingNames(new Map([[cited, "the one-line rule"]])),
  });
  try {
    const made = bodyOf(tree, [], READER, [], names.result.current)[0]?.runs[0]?.decision;
    expect(made?.quote).toBe("Keep it as the one-line rule says.");
    expect(made?.whole).toBe(stored);
  } finally {
    names.unmount();
  }
});

test("a person's decision whose question the tree does not hold is drawn as the agent's record", () => {
  const groups = bodyOf(issueTree([statement("r1"), decisionNode("d1")]), [
    decision({
      asks: ["an-ask-of-another-issue"],
      block_id: "d1",
      kind: "person",
      links: [shaped(statementRef("r1"))],
    }),
  ]);
  expect(groups[0]?.runs[0]?.decision).toMatchObject({ said: "agent", type: "decision" });
});

test("a statement's mark is how its checks stand at the commit the server names for each", () => {
  const passed = check({ block_id: "c1", results: [result({ id: "p1" })] });
  const failed = check({
    block_id: "c2",
    pass_stands: { answer: "no" },
    results: [result({ created_at: "2026-11-14T01:10:00Z", id: "f1", verdict: "fail" })],
  });
  const elsewhere = check({
    block_id: "c3",
    pass_stands: { answer: "no" },
    results: [
      result({
        commit_sha: OTHER_COMMIT,
        commit_stands: { answer: "other_commit" },
        created_at: "2026-11-13T00:00:00Z",
        id: "o1",
      }),
    ],
  });
  const unrun = check({ block_id: "c4", pass_stands: { answer: "no" }, results: [] });
  const groups = bodyOf(
    issueTree([
      statement("r1", { children: [checkNode(passed)] }),
      statement("r2", { children: [checkNode(passed), checkNode(failed)] }),
      statement("r3", { children: [checkNode(elsewhere)] }),
      statement("r4", { children: [checkNode(unrun)] }),
      statement("r5", { counts: { checks: 0, planTasks: 0 }, gaps: ["no_check"] }),
      statement("r6", { counts: { checks: 1, planTasks: 0 } }),
    ]),
    [],
    READER,
    [passed, failed, elsewhere, unrun]
  );
  expect(groups[0]?.runs[0]?.statements.map((one) => [one.node.id, one.mark])).toEqual([
    ["spec#b-r1", "met"],
    ["spec#b-r2", "not_met"],
    ["spec#b-r3", "unknown"],
    ["spec#b-r4", "unknown"],
    ["spec#b-r5", "no_check"],
    ["spec#b-r6", "unknown"],
  ]);
});

test("a row the filter kept that is no statement is in no run", () => {
  const tree = issueTree([
    statement("r1"),
    node({ id: "comment-1", text: "A remark the address names.", type: "comment" }),
  ]);
  const read = specDecidedBy({
    asksHeld: true,
    checks: [],
    decisions: decisionsRead([]),
    lineNames: NO_NAMES,
    nodeIdOf,
    reader: READER,
    root: tree,
    view: presetView(tree, "spec", "", new Set(["comment-1"])).root,
  });
  expect(
    read.groups.flatMap((group) =>
      group.runs.flatMap((run) => run.statements.map((one) => one.node.id))
    )
  ).toEqual(["spec#b-r1"]);
  expect(read.others.map((one) => one.id)).toEqual(["comment-1"]);
});

test("statements under different parents stand in groups of their own", () => {
  const groups = bodyOf(
    issueTree([
      answeredAsk("ask-1", { text: "Keep the memo in the pane." }, [statement("r1")]),
      answeredAsk("ask-2", { text: "Draw the decisions beside the statements." }, [
        statement("r2"),
        statement("r3"),
      ]),
      statement("r4"),
    ])
  );
  expect(
    groups.map((group) => [
      group.parent?.id,
      group.runs.flatMap((run) => run.statements.map((one) => one.node.id)).join(" "),
    ])
  ).toEqual([
    ["ask-1", "spec#b-r1"],
    ["ask-2", "spec#b-r2 spec#b-r3"],
    [undefined, "spec#b-r4"],
  ]);
  expect(groups[0]?.parent).toMatchObject({
    at: "2026-11-14T08:00:00Z",
    by: { id: "session-architect", kind: "agent" },
  });
});

test("a group's heading cut inside its parent's first sentence ends with an ellipsis", () => {
  const words = `This comment ${"runs on and on ".repeat(8)}until it ends.`;
  const groups = bodyOf(
    issueTree([
      node({ children: [statement("r1")], id: "comment-1", text: words, type: "comment" }),
    ])
  );
  const line = groups[0]?.parent?.line ?? "";
  expect(line.endsWith("…")).toBe(true);
  expect(line.length).toBeGreaterThan(1);
  expect(words.startsWith(line.slice(0, -1))).toBe(true);
});

test("a person's quote is the first sentence of their answer's plain words", () => {
  const stored = "Use [the one-line rule](dispatch://CORE-1/spec#b-r1). **Always** so.";
  const groups = bodyOf(
    issueTree([
      answeredAsk("ask-1", { text: stored }, [statement("r1")]),
      answeredAsk("ask-2", { text: "Keep `snake_case` *as is*. Then more." }, [statement("r2")]),
    ])
  );
  expect(groups[0]?.runs[0]?.decision?.quote).toBe("Use the one-line rule.");
  expect(groups[0]?.runs[0]?.decision?.whole).toBe(stored);
  expect(groups[1]?.runs[0]?.decision?.quote).toBe("Keep snake_case as is.");
});

test("a private-use character in a person's answer is quoted as written, beside a code span", () => {
  const groups = bodyOf(
    issueTree([
      answeredAsk("ask-1", { text: "Keep \ue02a and \ue05f, and `a*b` too." }, [statement("r1")]),
    ])
  );
  expect(groups[0]?.runs[0]?.decision?.quote).toBe("Keep \ue02a and \ue05f, and a*b too.");
});

test("a first sentence that opens with a numbered label holds the sentence after it", () => {
  expect(firstSentenceOf("1. Keep the old page. 2. Then drop it.")).toBe("1. Keep the old page.");
  expect(firstSentenceOf("R1. stands as written.")).toBe("R1. stands as written.");
  expect(firstSentenceOf("Done. Then more.")).toBe("Done.");
  expect(firstSentenceOf("R12345. Then more.")).toBe("R12345.");
});

test("a first sentence ends where every row of the sentence table ends it", () => {
  for (const row of SENTENCE_TABLE) {
    if (row.first === undefined) continue;
    expect(firstSentenceOf(row.text), row.id).toBe(row.first);
  }
});

test("a person's quote of each row of the sentence table is the row's stored first sentence", () => {
  for (const row of SENTENCE_TABLE) {
    const groups = bodyOf(issueTree([answeredAsk("ask-1", { text: row.text }), statement("r1")]), [
      decision({
        asks: ["ask-1"],
        block_id: "d1",
        kind: "person",
        links: [shaped(statementRef("r1"))],
      }),
    ]);
    expect(groups[0]?.runs[0]?.decision?.quote, row.id).toBe(row.stored);
  }
});

test("a first sentence runs past an abbreviation that a number follows", () => {
  expect(firstSentenceOf("Use the old page (see p. 4) for now. Then more.")).toBe(
    "Use the old page (see p. 4) for now."
  );
  expect(
    firstSentenceOf("Keep the memo, e.g. in the pane, and draw it whole (see p. 4). Then more.")
  ).toBe("Keep the memo, e.g. in the pane, and draw it whole (see p. 4).");
});

test("a first sentence runs past an abbreviation that 1 follows, and a list of two items starts at its 1", () => {
  expect(firstSentenceOf("Draw it whole, as on p. 1. Then more words follow.")).toBe(
    "Draw it whole, as on p. 1."
  );
  expect(firstSentenceOf("See fig. 1. It shows the cut.")).toBe("See fig. 1.");
  expect(firstSentenceOf("Two steps follow. 1. Open it. 2. Close it.")).toBe("Two steps follow.");
  expect(firstSentenceOf("1. Keep the old page. 2. Then drop it.")).toBe("1. Keep the old page.");
});

const LABELLED = lineNamesOf(KEY, { lines: new Map([[statementRef("r2"), "R2. Every address…"]]) });

test("a person's quote that cites a labelled statement ends where their sentence ends", () => {
  const stored = `Keep it as ${statementRef("r2")} says. Then more.`;
  const groups = bodyOf(
    issueTree([answeredAsk("ask-1", { text: stored }, [statement("r1")])]),
    [],
    READER,
    [],
    LABELLED
  );
  expect(groups[0]?.runs[0]?.decision?.quote).toBe("Keep it as R2. Every address… says.");
});

test("a person's answer written as a numbered list on one line is quoted to its first item", () => {
  const stored = "1. Keep the old page. 2. Then drop it.";
  const groups = bodyOf(issueTree([answeredAsk("ask-1", { text: stored }, [statement("r1")])]));
  const quote = groups[0]?.runs[0]?.decision?.quote ?? "";
  expect(quote, "the quote of a numbered answer ends at its first item's full stop").toMatch(
    /Keep the old page\.$/
  );
});

test("a person's answer written as a bulleted list is quoted by its first item alone", () => {
  const groups = bodyOf(
    issueTree([answeredAsk("ask-1", { text: "- keep it\n- drop it" }), statement("r1")]),
    [
      decision({
        asks: ["ask-1"],
        block_id: "d1",
        kind: "person",
        links: [shaped(statementRef("r1"))],
      }),
    ]
  );
  expect(groups[0]?.runs[0]?.decision?.quote).toBe("keep it");
});

test("a question line is its first block's line, cut before the reference in it is named", () => {
  const ask = {
    ...answeredAsk("ask-1", { text: "Keep it." }, [statement("r1")]),
    text: `Does ${statementRef("r2")} keep its address\n\nThe old page kept it. Then more.`,
  };
  const groups = bodyOf(issueTree([ask]), [], READER, [], LABELLED);
  expect(groups[0]?.runs[0]?.decision?.question).toBe("Does R2. Every address… keep its address");
});

test("a question is given by its first sentence whole, past 100 characters", () => {
  const first =
    "Should the Spec view draw every statement of the spec whole, with each of its words, rather than cut it at six lines?";
  expect(first.length).toBeGreaterThan(100);
  const text = `${first} Then a second sentence follows it.`;
  const groups = bodyOf(
    issueTree([
      { ...answeredAsk("ask-1", { text: "Keep it whole." }, [statement("r1")]), text },
      { ...answeredAsk("ask-2", { text: "Keep it whole." }), text },
      statement("r2"),
    ]),
    [
      decision({
        asks: ["ask-2"],
        block_id: "d1",
        kind: "person",
        links: [shaped(statementRef("r2"))],
      }),
    ]
  );
  expect(groups.map((group) => group.runs[0]?.decision?.question)).toEqual([first, first]);
});

test("a statement changed after the tie of the decision heading its run, and only that tie, carries Changed since", () => {
  const tie = (block: string, changed: boolean) => ({
    ...shaped(statementRef(block)),
    changed_since_tie: changed,
    created_at: "2026-11-14T10:00:00Z",
    text_changed_at: "2026-11-14T09:00:00Z",
  });
  const groups = bodyOf(
    issueTree([
      answeredAsk("ask-1", { text: "Keep it whole." }, [statement("r6")]),
      ...["r1", "r2", "r5", "r7"].map((block) => statement(block)),
      ...["d1", "d2", "d3", "d4"].map((block) => decisionNode(block)),
    ]),
    [
      decision({
        block_id: "d1",
        kind: "agent",
        links: [
          tie("r1", true),
          tie("r2", false),
          tie("r5", true),
          { ...tie("r5", false), from_block: "d1-again" },
          tie("r7", false),
        ],
      }),
      decision({ block_id: "d2", kind: "agent", links: [tie("r2", true)] }),
      decision({ block_id: "d3", kind: "agent", links: [tie("r6", true)] }),
      decision({
        asks: ["ask-1"],
        block_id: "d4",
        kind: "person",
        links: [tie("r6", true)],
      }),
    ]
  );
  const changed = Object.fromEntries(
    groups.flatMap((group) =>
      group.runs.flatMap((run) =>
        run.statements.map((one) => [one.node.id.replace("spec#b-", ""), one.changedSince])
      )
    )
  );
  expect(changed).toEqual({
    r1: true,
    r2: false,
    r5: false,
    r6: false,
    r7: false,
  });
});

test("a group's heading counts a reference in its parent's line as its name, which ends no sentence", () => {
  const before = "The heading keeps every word its author wrote whole on one line, as ";
  const groups = bodyOf(
    issueTree([
      node({
        children: [statement("r1")],
        id: "comment-1",
        text: `${before}${statementRef("r2")} says. Then more.`,
        type: "comment",
      }),
    ]),
    [],
    READER,
    [],
    LABELLED
  );
  expect(groups[0]?.parent?.line).toBe(`${before}R2. Every address… says.`);
});

test("an agent's decision with no node is quoted by the first block of its own words", () => {
  const text = "## Keep it\n\nKeep the model pure.";
  const tree = {
    content: [
      { attrs: { level: 2 }, content: [{ text: "Read once", type: "text" }], type: "heading" },
      { content: [{ text: "Keep the model pure.", type: "text" }], type: "paragraph" },
    ],
    type: "doc",
  };
  const groups = bodyOf(issueTree([statement("r1"), statement("r2"), statement("r3")]), [
    decision({ block_id: "d7", kind: "agent", links: [shaped(statementRef("r1"))], text }),
    decision({
      block_id: "d8",
      kind: "agent",
      links: [shaped(statementRef("r2"))],
      text,
      text_tree: tree,
    }),
    decision({
      block_id: "d9",
      kind: "agent",
      links: [shaped(statementRef("r3"))],
      text: "![The tree](tree.png)\n\n---\n\nKeep the model pure. The page reads it.",
    }),
  ]);
  expect(groups[0]?.runs.map((run) => [run.decision?.node, run.decision?.quote])).toEqual([
    [undefined, "Keep it"],
    [undefined, "Read once"],
    [undefined, "Keep the model pure."],
  ]);
});
