import { beforeAll, expect, test } from "bun:test";

import type { ArtifactBlock, Decision, DecisionLink, DisplayTree } from "../../../api/types";
import { type ChangeComment, inReviewList } from "../../decision-card/decision-changes";
import { decision, KEY } from "../../decision-card/decision-fixture";
import { withEntries } from "../../issue/decision-entries";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { decisionChanges } from "../decision-review";
import type { DocumentBlocks, TreeNode } from "../issue-tree";
import { NODE_TYPE_NAMES } from "../page-words";
import { presetView } from "../presets";
import { parentLinkWords } from "../projection-fixture";
import { nodeIdOf as issueNodeIdOf } from "../statement-rules";
import {
  AGENT,
  answeredAsk,
  ask,
  closing,
  decisionNode,
  decisionsRead,
  entryOf,
  issueDetails,
  issueTree,
  node,
  openAsk,
  personDecision,
  READER,
  READER_ACTOR,
  SPEC_DOCUMENT,
  SPEC_SLUG,
  shaped,
  specRef,
  statement,
} from "./decisions-fixtures";
import {
  conversationPath,
  type DecisionsAsk,
  type DecisionsParts,
  decisionsParts,
} from "./decisions-parts";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const nodeIdOf = issueNodeIdOf(issueDetails());

function specBlocks(made: readonly Decision[]): DocumentBlocks[] {
  const block = (id: string, at: number): ArtifactBlock => ({
    attributes: [],
    from: at * 2,
    id,
    references: { asks: 0, comments: 0 },
    to: at * 2 + 1,
    token: id,
    type: "decision",
  });
  return [
    {
      artifactId: SPEC_DOCUMENT.id,
      blocks: made.filter((one) => one.kind === "agent").map((one, at) => block(one.block_id, at)),
    },
  ];
}

function partsOf(
  children: readonly TreeNode[],
  made: readonly Decision[] = [],
  asks: readonly DecisionsAsk[] = [],
  view?: TreeNode,
  comments: readonly ChangeComment[] = []
): DecisionsParts {
  const decisions = decisionsRead(made);
  return decisionsParts({
    asks,
    changes: decisionChanges(decisions, comments, issueDetails(), specBlocks(made)),
    decisions,
    issueKey: KEY,
    nodeIdOf,
    reader: READER,
    root: issueTree(children),
    ...(view === undefined ? {} : { view }),
  });
}

function idsOf(parts: DecisionsParts): Record<keyof DecisionsParts, string[]> {
  const ids = (entries: readonly { readonly node: TreeNode }[]) =>
    entries.map((entry) => entry.node.id);
  return {
    agents: ids(parts.agents),
    named: ids(parts.named),
    open_questions: ids(parts.open_questions),
    others: ids(parts.others),
    review: ids(parts.review),
    yours: ids(parts.yours),
  };
}

const D = (block: string) => decisionNode(block).id;

test("each ask and each decision stands in one of the four parts", () => {
  const parts = partsOf(
    [
      statement("s1"),
      statement("s2"),
      openAsk("q-agent", false),
      openAsk("q-open"),
      answeredAsk("a-old", { at: "2026-11-12T09:00:00Z", text: "The first one." }),
      answeredAsk("a-new", { at: "2026-11-14T09:00:00Z", text: "The second one." }),
      ask("a-declined", { state: "declined" }),
      decisionNode("review"),
      decisionNode("kept"),
      decisionNode("untied"),
      decisionNode("replaced"),
    ],
    [
      decision("review", { links: [shaped(specRef("s1"))] }),
      decision("kept", {
        kept: {
          artifact_id: SPEC_DOCUMENT.id,
          block_id: "kept",
          changed_version: 1,
          kept_at: "2026-11-15T09:00:00Z",
          kept_by: "alice",
        },
        links: [shaped(specRef("s2"))],
        waiting_review: false,
      }),
      decision("untied"),
      decision("replaced", {
        links: [shaped(specRef("s1"))],
        replaced: true,
        waiting_review: false,
      }),
    ],
    [closing("a-declined", { at: "2026-11-13T09:00:00Z", kind: "declined" })]
  );

  expect(idsOf(parts)).toEqual({
    agents: [D("untied"), D("replaced")],
    named: [],
    open_questions: ["q-open", "q-agent"],
    others: [],
    review: [D("review")],
    yours: [D("kept"), "a-new", "a-declined", "a-old"],
  });
  const drawn = Object.values(idsOf(parts)).flat();
  expect(drawn).not.toContain(statement("s1").id);
  expect(drawn).not.toContain(KEY);
});

test("the review list is read from the shaped ties alone", () => {
  const made = [
    decision("older", {
      changed_at: "2026-11-10T12:00:00Z",
      links: [shaped(specRef("s1"))],
    }),
    decision("newer", {
      changed_at: "2026-11-11T12:00:00Z",
      links: [shaped(specRef("s2"))],
    }),
    decision("note", { links: [shaped(specRef("callout"))] }),
    decision("nothing"),
  ];
  const parts = partsOf(
    [
      statement("s1"),
      statement("s2"),
      node({ id: `${SPEC_SLUG}#b-callout`, reference: specRef("callout"), type: "callout" }),
      decisionNode("older"),
      decisionNode("newer"),
      decisionNode("note"),
      decisionNode("nothing"),
    ],
    made
  );

  expect(idsOf(parts).review).toEqual([D("newer"), D("older")]);
  expect(idsOf(parts).agents).toEqual([D("note"), D("nothing")]);
  expect(idsOf(parts).yours).toEqual([]);
  expect([...parts.review, ...parts.agents].map((entry) => entry.standing)).toEqual([
    "waiting_review",
    "waiting_review",
    "waiting_review",
    "waiting_review",
  ]);

  const isStatement = (reference: string) => /#b-s\d$/.test(reference);
  expect(made.map((row) => inReviewList(entryOf(row), isStatement))).toEqual([
    true,
    true,
    false,
    false,
  ]);
  expect(
    inReviewList(
      entryOf(decision("kept", { links: [shaped(specRef("s1"))], waiting_review: false })),
      isStatement
    )
  ).toBe(false);
});

test("a tie counts where it names a statement of this issue", () => {
  const { ref: _address, ...unaddressed }: DecisionLink["to"] = shaped(specRef("s1")).to;
  const parts = partsOf(
    [statement("s1"), decisionNode("foreign"), decisionNode("unreadable"), decisionNode("pinned")],
    [
      decision("foreign", { links: [shaped("dispatch://CORE-2/spec#b-s1")] }),
      decision("unreadable", { links: [{ ...shaped(specRef("s1")), to: unaddressed }] }),
      decision("pinned", { links: [shaped(`${specRef("s1")}@v3`)] }),
    ]
  );

  expect(idsOf(parts).review).toEqual([D("pinned")]);
  expect(idsOf(parts).agents).toEqual([D("foreign"), D("unreadable")]);
});

test("a person's decision is the answered ask's entry with its ties, and a reading is none", () => {
  const reading = (id: string) =>
    node({
      author: AGENT,
      id: `${SPEC_SLUG}#b-${id}`,
      reference: specRef(id),
      text: "The planner reads the answer as one rail for every width.",
      type: "reading",
    });
  const children = [
    statement("s1"),
    statement("s2"),
    answeredAsk(
      "a1",
      { at: "2026-11-12T09:00:00Z", text: "Keep the rail." },
      { children: [reading("g1")] }
    ),
    openAsk("q1", true, { children: [reading("g2")] }),
  ];
  const made = [personDecision("a1", { links: [shaped(specRef("s1")), shaped(specRef("s2"))] })];
  const views = [
    undefined,
    presetView(issueTree(children), "decisions", "", new Set<string>()).root,
  ];

  for (const view of views) {
    const parts = partsOf(children, made, [], view);
    const all = Object.values(idsOf(parts)).flat();
    expect(all, "the filter drew an agent's reading").not.toContain(reading("g1").id);
    expect(all, "the filter drew an agent's reading").not.toContain(reading("g2").id);
    expect(idsOf(parts).yours).toEqual(["a1"]);
    expect(parts.yours[0]?.shapes.map((shape) => shape.id)).toEqual([
      statement("s1").id,
      statement("s2").id,
    ]);
    expect(idsOf(parts).open_questions).toEqual(["q1"]);
    expect(parts.open_questions[0]?.shapes).toEqual([]);
    expect([...idsOf(parts).agents, ...idsOf(parts).review, ...idsOf(parts).others]).toEqual([]);
  }
});

test("a person's section of the release before is the entry of the ask it cites, with its ties", () => {
  const children = [
    statement("s1"),
    statement("s2"),
    answeredAsk("a1", { at: "2026-11-12T09:00:00Z", text: "Keep the rail." }),
  ];
  const section = personDecision("a1", {
    block_id: "h-rail",
    links: [shaped(specRef("s1")), shaped(specRef("s2"))],
    ref: `dispatch://${KEY}/artifact/decisions-md#b-h-rail`,
    text: "## Keep the rail\n\nOne rail for every width.",
  });
  const decisions = withEntries(
    {
      decisions: [section],
      document: `dispatch://${KEY}/artifact/decisions-md`,
      open_questions: [],
    },
    KEY
  );
  const parts = decisionsParts({
    asks: [],
    decisions,
    issueKey: KEY,
    nodeIdOf,
    reader: READER,
    root: issueTree(children),
  });

  expect(idsOf(parts).yours).toEqual(["a1"]);
  expect(parts.yours[0]?.shapes.map((shape) => shape.id)).toEqual([
    statement("s1").id,
    statement("s2").id,
  ]);
  expect([...idsOf(parts).agents, ...idsOf(parts).review, ...idsOf(parts).others]).toEqual([]);
});

test("another person's answer, decline and keep stand with what others decided", () => {
  const bob = { id: "bob", kind: "user" as const };
  const parts = partsOf(
    [
      statement("s1"),
      answeredAsk("a-mine", { at: "2026-11-14T09:00:00Z", text: "Mine." }),
      answeredAsk("a-bobs", { at: "2026-11-13T09:00:00Z", by: bob, text: "Bob's." }),
      ask("declined-by-bob", { state: "declined" }),
      decisionNode("kept-by-bob"),
    ],
    [
      decision("kept-by-bob", {
        kept: {
          artifact_id: SPEC_DOCUMENT.id,
          block_id: "kept-by-bob",
          changed_version: 1,
          kept_at: "2026-11-15T09:00:00Z",
          kept_by: "bob",
        },
        links: [shaped(specRef("s1"))],
        waiting_review: false,
      }),
    ],
    [closing("declined-by-bob", { actor: bob, at: "2026-11-12T09:00:00Z", kind: "declined" })]
  );

  expect(idsOf(parts).yours).toEqual(["a-mine"]);
  expect(idsOf(parts).others).toEqual([D("kept-by-bob"), "a-bobs", "declined-by-bob"]);
});

test("a decision the reader asked to change leaves the review list and carries the change", () => {
  const comment = (id: string, block: string, at: string): ChangeComment => ({
    anchor: {
      artifact_id: SPEC_DOCUMENT.id,
      block_id: null,
      mark_id: `mark-${id}`,
      orphaned: false,
      quote: `The decision ${block}.`,
      version: 1,
    },
    author: READER_ACTOR,
    body: `Change ${block}, please.`,
    created_at: at,
    deleted_at: null,
    edited_at: null,
    id,
  });
  const parts = partsOf(
    [statement("s1"), decisionNode("asked"), decisionNode("stale"), decisionNode("waits")],
    [
      decision("asked", { links: [shaped(specRef("s1"))] }),
      decision("stale", { links: [shaped(specRef("s1"))] }),
      decision("waits", { links: [shaped(specRef("s1"))] }),
    ],
    [],
    undefined,
    [
      comment("c-new", "asked", "2026-11-12T09:00:00Z"),
      comment("c-old", "stale", "2026-11-09T09:00:00Z"),
    ]
  );

  expect(idsOf(parts).review).toEqual([D("stale"), D("waits")]);
  expect(idsOf(parts).yours).toEqual([D("asked")]);
  expect(parts.yours[0]).toMatchObject({
    at: "2026-11-12T09:00:00Z",
    change: {
      at: "2026-11-12T09:00:00Z",
      body: "Change asked, please.",
      by: READER_ACTOR,
      editedAt: null,
      id: "c-new",
      path: `/issues/${KEY}/comments/c-new`,
    },
    standing: "change_requested",
  });
  const isStatement = (reference: string) => /#b-s\d$/.test(reference);
  expect(
    inReviewList(entryOf(decision("asked", { links: [shaped(specRef("s1"))] })), isStatement, true)
  ).toBe(false);
});

test("a declined ask names who declined it and carries their note", () => {
  const parts = partsOf(
    [
      ask("with-note", { state: "declined" }),
      ask("no-note", { state: "declined" }),
      ask("taken-back", { state: "retracted" }),
    ],
    [],
    [
      closing("with-note", {
        at: "2026-11-13T09:00:00Z",
        kind: "declined",
        reason: "The release owner decides this one.",
      }),
      closing("no-note", { at: "2026-11-12T09:00:00Z", kind: "declined" }),
      closing("taken-back", {
        actor: AGENT,
        at: "2026-11-11T09:00:00Z",
        kind: "retracted",
        reason: "Asked twice.",
      }),
    ]
  );

  expect(idsOf(parts).yours).toEqual(["with-note", "no-note"]);
  expect(idsOf(parts).others).toEqual(["taken-back"]);
  const [withNote, noNote] = parts.yours;
  const [takenBack] = parts.others;
  expect(withNote).toMatchObject({
    declined: {
      by: READER_ACTOR,
      note: "The release owner decides this one.",
      source: { id: "with-note", issue: KEY, kind: "ask" },
    },
    kind: "ask",
  });
  expect(withNote?.node.answer).toBeUndefined();
  expect(noNote?.kind === "ask" ? noNote.declined : undefined).toEqual({
    by: READER_ACTOR,
    source: { document: undefined, id: "no-note", issue: KEY, kind: "ask" },
  });
  expect(takenBack?.kind === "ask" ? takenBack.declined : "none").toBeUndefined();
});

test("closed asks stand by the time each closed, newest first", () => {
  const parts = partsOf(
    [
      ask("untimed", { at: "not a time", state: "resolved" }),
      answeredAsk("answered-12", { at: "2026-11-12T09:00:00Z", text: "Yes." }),
      ask("declined-14", { at: "2026-11-01T09:00:00Z", state: "declined" }),
      answeredAsk("answered-13-first", { at: "2026-11-13T09:00:00.5Z", text: "No." }),
      answeredAsk("answered-13-second", { at: "2026-11-13T09:00:00.500Z", text: "No." }),
      ask("asked-10", { at: "2026-11-10T08:00:00Z", state: "withdrawn" }),
    ],
    [],
    [closing("declined-14", { at: "2026-11-14T09:00:00Z", kind: "declined" })]
  );

  expect(idsOf(parts).yours).toEqual([
    "declined-14",
    "answered-13-first",
    "answered-13-second",
    "answered-12",
  ]);
  expect(parts.yours.map((entry) => entry.at)).toEqual([
    "2026-11-14T09:00:00Z",
    "2026-11-13T09:00:00.5Z",
    "2026-11-13T09:00:00.500Z",
    "2026-11-12T09:00:00Z",
  ]);
  expect(idsOf(parts).others).toEqual(["asked-10", "untimed"]);
  expect(parts.others.map((entry) => entry.at)).toEqual(["2026-11-10T08:00:00Z", undefined]);
});

test("a kept decision names who kept it, and one changed since waits again", () => {
  const keep = {
    artifact_id: SPEC_DOCUMENT.id,
    block_id: "kept",
    changed_version: 1,
    kept_at: "2026-11-15T09:00:00Z",
    kept_by: "alice",
  };
  const parts = partsOf(
    [statement("s1"), decisionNode("kept"), decisionNode("changed"), decisionNode("loose")],
    [
      decision("kept", { kept: keep, links: [shaped(specRef("s1"))], waiting_review: false }),
      decision("changed", {
        kept: { ...keep, block_id: "changed" },
        links: [shaped(specRef("s1"))],
        waiting_review: true,
      }),
      decision("loose", { kept: { ...keep, block_id: "loose" }, waiting_review: false }),
    ]
  );

  expect(idsOf(parts)).toMatchObject({
    agents: [D("loose")],
    review: [D("changed")],
    yours: [D("kept")],
  });
  expect(parts.yours[0]).toMatchObject({
    at: "2026-11-15T09:00:00Z",
    keptBy: { id: "alice", kind: "user" },
    standing: "kept",
  });
  expect(parts.review[0]).toMatchObject({ standing: "waiting_review" });
  expect(parts.review[0]?.keptBy).toBeUndefined();
  expect(parts.agents[0]).toMatchObject({
    keptBy: { id: "alice", kind: "user" },
    standing: "kept",
  });
});

test("a decision block a person decided stands in the decider's part, tied or not", () => {
  const alice = { id: READER, kind: "person" };
  const bob = { id: "bob", kind: "person" };
  const parts = partsOf(
    [
      statement("s1"),
      decisionNode("mine-tied"),
      decisionNode("mine-loose"),
      decisionNode("bobs-tied"),
      decisionNode("bobs-replaced"),
      decisionNode("agents"),
    ],
    [
      decision("mine-tied", {
        changed_at: "2026-11-14T09:00:00Z",
        decided_by: alice,
        links: [shaped(specRef("s1"))],
        waiting_review: false,
      }),
      decision("mine-loose", {
        changed_at: "2026-11-13T09:00:00Z",
        decided_by: alice,
        waiting_review: false,
      }),
      decision("bobs-tied", {
        changed_at: "2026-11-12T09:00:00Z",
        decided_by: bob,
        links: [shaped(specRef("s1"))],
        waiting_review: false,
      }),
      decision("bobs-replaced", {
        changed_at: "2026-11-11T09:00:00Z",
        decided_by: bob,
        replaced: true,
        waiting_review: false,
      }),
      decision("agents", { links: [shaped(specRef("s1"))] }),
    ]
  );

  expect(idsOf(parts)).toEqual({
    agents: [],
    named: [],
    open_questions: [],
    others: [D("bobs-tied"), D("bobs-replaced")],
    review: [D("agents")],
    yours: [D("mine-tied"), D("mine-loose")],
  });
  expect(parts.yours[0]).toMatchObject({ at: "2026-11-14T09:00:00Z", kind: "decision" });
  expect(parts.others[1]).toMatchObject({ standing: "replaced" });
});

test("a decision that shaped three statements is one entry that reaches all three", () => {
  const parts = partsOf(
    [
      statement("s1", { text: "The first statement holds. And more." }),
      statement("s2"),
      statement("s3"),
      decisionNode("wide"),
    ],
    [
      decision("wide", {
        links: [
          shaped(specRef("s1")),
          shaped(specRef("s2"), true),
          shaped(specRef("s3")),
          shaped(specRef("s1")),
        ],
      }),
    ]
  );

  expect(idsOf(parts).review).toEqual([D("wide")]);
  expect(
    parts.review[0]?.shapes.map(({ id, node, path, stale }) => ({
      id,
      line: parentLinkWords(node),
      path,
      stale,
    }))
  ).toEqual([
    {
      id: statement("s1").id,
      line: "The first statement holds.",
      path: `/issues/${KEY}/conversation#b-s1`,
      stale: false,
    },
    {
      id: statement("s2").id,
      line: "The page draws s2.",
      path: `/issues/${KEY}/conversation#b-s2`,
      stale: true,
    },
    {
      id: statement("s3").id,
      line: "The page draws s3.",
      path: `/issues/${KEY}/conversation#b-s3`,
      stale: false,
    },
  ]);
});

test("each entry carries its address in the conversation and its parent's line", () => {
  const parts = partsOf(
    [
      statement("s1"),
      openAsk("q1", true, {
        children: [decisionNode("under")],
        text: "On a phone, where does the box sit? It is one line today.",
      }),
      decisionNode("top"),
    ],
    [
      decision("under", { links: [shaped(specRef("s1"))] }),
      decision("top", { links: [shaped(specRef("s1"))] }),
    ]
  );

  expect(parts.open_questions[0]).toMatchObject({ path: `/issues/${KEY}/asks/q1` });
  expect(parts.open_questions[0]?.parent).toBeUndefined();
  const under = parts.review.find((entry) => entry.node.id === D("under"));
  expect(under).toMatchObject({
    parent: { id: "q1", type: "ask" },
    path: `/issues/${KEY}/conversation#b-under`,
  });
  expect(under?.parent === undefined ? undefined : parentLinkWords(under.parent)).toBe(
    "On a phone, where does the box sit?"
  );
  expect(parts.review.find((entry) => entry.node.id === D("top"))?.parent).toBeUndefined();

  expect(conversationPath({ reference: specRef("d1") })).toBe(`/issues/${KEY}/conversation#b-d1`);
  expect(conversationPath({})).toBeUndefined();
  expect(conversationPath({ reference: `dispatch://${KEY}` })).toBeUndefined();
});

test("a parent's line and a statement's line are cut from the node's first block", () => {
  const words = Array.from({ length: 30 }, (_unused, at) => `word${at + 1}`).join(" ");
  const headed: DisplayTree = {
    content: [
      {
        attrs: { level: 2 },
        content: [{ text: "Where the box sits", type: "text" }],
        type: "heading",
      },
      {
        content: [{ text: "On a phone, the box sits under the rows.", type: "text" }],
        type: "paragraph",
      },
    ],
    type: "doc",
  };
  const parts = partsOf(
    [
      statement("s1", { text: `The page draws ${words} at last.` }),
      statement("s2", { text: "" }),
      openAsk("q1", true, {
        children: [decisionNode("headed")],
        text: "## Where the box sits\n\nOn a phone, the box sits under the rows.",
        tree: headed,
      }),
      openAsk("q2", true, { children: [decisionNode("wordless")], text: "" }),
    ],
    [
      decision("headed", { links: [shaped(specRef("s1")), shaped(specRef("s2"))] }),
      decision("wordless", { links: [shaped(specRef("s1"))] }),
    ]
  );
  const entry = (block: string) => parts.review.find((one) => one.node.id === D(block));

  const parentLine = (block: string) => {
    const parent = entry(block)?.parent;
    return parent === undefined
      ? undefined
      : {
          id: parent.id,
          line: parentLinkWords(parent),
          reference: parent.reference,
          type: parent.type,
        };
  };
  expect(parentLine("headed")).toEqual({
    id: "q1",
    line: "Where the box sits",
    reference: `dispatch://${KEY}/ask/q1`,
    type: "ask",
  });
  expect(parentLine("wordless")).toEqual({
    id: "q2",
    line: NODE_TYPE_NAMES.ask,
    reference: `dispatch://${KEY}/ask/q2`,
    type: "ask",
  });
  expect(entry("headed")?.shapes.map((one) => parentLinkWords(one.node))).toEqual([
    "The page draws word1 word2 word3 word4 word5 word6 word7 word8 word9 word10 word11 word12 word13…",
    NODE_TYPE_NAMES.requirement,
  ]);
});

test("a decision drawn under two parents is one entry", () => {
  const parts = partsOf(
    [
      statement("s1"),
      openAsk("q1", true, { children: [decisionNode("twice")] }),
      openAsk("q2", true, { children: [decisionNode("twice", { transcluded: true })] }),
    ],
    [decision("twice", { links: [shaped(specRef("s1"))] })]
  );

  expect(idsOf(parts).review).toEqual([D("twice")]);
  expect(parts.review[0]?.parent?.id).toBe("q1");
});

test("the parts hold the nodes the filter's view left", () => {
  const children = [
    statement("s1"),
    openAsk("q1"),
    openAsk("q2"),
    decisionNode("one"),
    decisionNode("two"),
  ];
  const made = [
    decision("one", { links: [shaped(specRef("s1"))] }),
    decision("two", { links: [shaped(specRef("s1"))] }),
  ];
  const view = issueTree([openAsk("q2"), decisionNode("two")]);

  expect(idsOf(partsOf(children, made, [], view))).toEqual({
    agents: [],
    named: [],
    open_questions: ["q2"],
    others: [],
    review: [D("two")],
    yours: [],
  });
  expect(partsOf(children, made, [], view).review[0]?.shapes).toHaveLength(1);
});

test("the parts are read before every read has answered", () => {
  const parts = decisionsParts({
    asks: undefined,
    decisions: undefined,
    issueKey: KEY,
    nodeIdOf,
    reader: undefined,
    root: issueTree([openAsk("q1"), ask("closed", { state: "declined" }), decisionNode("early")]),
  });

  expect(idsOf(parts)).toEqual({
    agents: [D("early")],
    named: [],
    open_questions: ["q1"],
    others: ["closed"],
    review: [],
    yours: [],
  });
  expect(parts.others[0]?.kind === "ask" ? parts.others[0].declined : "none").toBeUndefined();
  expect(parts.agents[0]?.standing).toBeUndefined();
});

test("a comment the address names is an entry of its own", () => {
  const change = node({
    id: "comment-1",
    reference: `dispatch://${KEY}/comment/comment-1`,
    text: "Make the rail narrower.",
    type: "comment",
  });
  const children = [statement("s1"), openAsk("q1"), decisionNode("one", { children: [change] })];
  const made = [decision("one", { links: [shaped(specRef("s1"))] })];
  const view = presetView(issueTree(children), "decisions", "", new Set([change.id])).root;
  const parts = partsOf(children, made, [], view);

  expect(idsOf(parts)).toEqual({
    agents: [],
    named: ["comment-1"],
    open_questions: ["q1"],
    others: [],
    review: [D("one")],
    yours: [],
  });
  expect(parts.named[0]).toMatchObject({
    kind: "named",
    parent: { id: D("one"), type: "decision" },
    path: `/issues/${KEY}/comments/comment-1`,
    shapes: [],
  });
  expect(idsOf(partsOf(children, made)).named).toEqual([]);
});
