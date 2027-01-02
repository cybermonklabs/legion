import { expect, test } from "bun:test";

import type {
  Artifact,
  ArtifactBlock,
  Comment,
  Decision,
  DecisionEntry,
  DisplayTree,
  IssueCoverage,
  IssueDecisions,
  IssueDetails,
} from "@legion/contracts";
import { waitingItems } from "../dashboard/useWaitingItems";
import { anchorQuote, changeAnchor } from "../decision-card/change-anchor";
import { wordsOf } from "../refs/tree-fragment";
import { changeDocumentIds, decisionChangeComments, decisionChanges } from "./decision-review";
import { buildIssueTree, type DocumentBlocks, isStatement, type TreeNode } from "./issue-tree";
import { nodesInOrder } from "./tree-keys";

const KEY = "CORE-1";

type OpenAsk = NonNullable<IssueDetails["open_asks"]>[number];

function issueDocument(id: string, slug: string, primary = false): Artifact {
  return {
    created_at: "2026-11-05T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id,
    issue_key: KEY,
    kind: "doc",
    name: slug,
    primary,
    project: "CORE",
    ref_key: `artifact:${id}`,
    session_id: null,
    slug,
    versions: [],
  };
}

const spec = issueDocument("artifact-spec", "spec", true);

function openAsk(id: string, kind: "approval" | "question", person: string): OpenAsk {
  return {
    anchor: null,
    answer: null,
    artifact_id: kind === "approval" ? spec.id : null,
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    author: { id: "planner", kind: "session" },
    block_id: null,
    created_at: "2026-11-05T00:00:00Z",
    edited_at: null,
    id,
    issue_key: KEY,
    kind,
    last_reply: null,
    multiple: false,
    options: [],
    question: `Ask ${id}?`,
    state: "open",
    urgency: "med",
    waiting_on: "human",
    waiting_on_person: person,
  };
}

const issue: IssueDetails = {
  advances: [],
  advances_revision: 0,
  artifacts: [spec],
  assignee: "alice",
  blocked_by: [],
  needs: [],
  children: [],
  claim: null,
  closed_at: null,
  components: { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
  created_at: "2026-11-05T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  decisions_artifact_id: "",
  design_gates: [],
  due_date: null,
  external_links: [],
  holder_state: null,
  key: KEY,
  labels: [],
  last_seen: null,
  last_seq: 1,
  number: 1,
  open_asks: [
    openAsk("mine", "question", "alice"),
    openAsk("theirs", "question", "bob"),
    openAsk("approve-spec", "approval", "alice"),
  ],
  parent: null,
  plan_artifact_id: "",
  primary_artifact_id: spec.id,
  priority: null,
  priority_from: null,
  resolved_priority: null,
  progress: { children: null, tasks: null },
  project: "CORE",
  rank: "U",
  referenced_by_count: null,
  repo: null,
  resolved_repo: null,
  route: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
  status: "todo",
  takeable_at: null,
  title: "The issue page draws one ordered body",
  updated_at: "2026-11-05T00:00:00Z",
  verification_artifact_id: "",
};

const coverage: IssueCoverage = {
  gaps: [],
  has_plan: false,
  issue: KEY,
  requirements: [
    {
      block_id: "r1",
      checks: 1,
      gaps: [],
      plan_tasks: 0,
      ref: `dispatch://${KEY}/spec#b-r1`,
      text: "The first.",
    },
  ],
  spec_artifact_id: spec.id,
};

function decisionText(blockId: string, own: string): string {
  return `:::decision{#${blockId}}\n${own}\n:::\n`;
}

function waitingDecision(blockId: string, shaped: readonly string[]): Decision {
  return {
    asks: [],
    block_id: blockId,
    changed_at: "2026-11-05T10:00:00Z",
    changed_version: 2,
    heading: `Decision ${blockId}`,
    kept: null,
    kind: "agent",
    links: shaped.map((one) => ({
      changed_since_tie: false,
      created_at: "2026-11-05T00:00:00Z",
      created_version: 1,
      from_block: blockId,
      stale: false,
      to: {
        block_id: one,
        changed_at: null,
        changed_by: null,
        id: spec.id,
        kind: "block",
        made_at: null,
        made_by: null,
        parent: null,
        parent_version: null,
        ref: `dispatch://${KEY}/spec#b-${one}`,
      },
    })),
    ref: `dispatch://${KEY}/spec#b-${blockId}`,
    replaced: false,
    text: decisionText(blockId, `## Decision ${blockId}\n\nThe words of ${blockId}.`),
    text_sha256: "sum",
    unsure: false,
    waiting_review: true,
  };
}

function entryOf(decision: Decision): DecisionEntry {
  const node = `${spec.ref_key}#${decision.block_id}`;
  return {
    answer: null,
    answer_state: null,
    answered_at: null,
    answered_by: null,
    changed_at: decision.changed_at,
    changed_version: decision.changed_version,
    decided_by: { id: "planner", kind: "session" },
    declined: false,
    declined_note: null,
    document: {
      artifact_id: spec.id,
      block: node,
      block_id: decision.block_id,
      ref: `dispatch://${KEY}/spec`,
    },
    from_ask: decision.asks ?? [],
    kept: decision.kept,
    kept_by: decision.kept?.kept_by ?? null,
    kept_text_sum: decision.kept === null ? null : decision.text_sha256,
    kind: "agent",
    multiple: null,
    node: { id: node, kind: "block" },
    options: null,
    question: null,
    readings: [],
    ref: decision.ref,
    replaced: decision.replaced,
    resolution: null,
    selected: null,
    shaped: decision.links,
    text: decision.text,
    text_sha256: decision.text_sha256,
    ...(decision.text_tree === undefined ? {} : { text_tree: decision.text_tree }),
    uncertainty: decision.unsure ? "high" : null,
    uncertainty_reason: null,
    urgency: null,
    waiting_review: decision.waiting_review,
  };
}

function decisionsRead(rows: readonly Decision[]): IssueDecisions {
  return {
    decisions: [],
    document: null,
    entries: rows.map(entryOf),
    open_questions: [],
  };
}

const decisions = decisionsRead([
  waitingDecision("listed", ["r1"]),
  waitingDecision("untied", []),
  waitingDecision("changed", ["r1"]),
]);

const change: Comment = {
  anchor: {
    artifact_id: spec.id,
    block_id: "changed-words",
    mark_id: "change-1",
    orphaned: false,
    quote: "The words of changed.",
    version: 3,
  },
  answers: null,
  artifact_id: spec.id,
  direct_session_id: null,
  broadcast_id: null,
  ask_id: null,
  author: { id: "alice", kind: "user" },
  body: "Say which pages this covers.",
  created_at: "2026-11-05T11:00:00Z",
  deleted_at: null,
  deleted_by: null,
  deliveries: [],
  edited_at: null,
  id: "change-1",
  issue_key: KEY,
  mentions: [],
  reply_block: null,
  reply_to: null,
  resolved: false,
  resolved_at: null,
  resolved_by: null,
  suggestion: null,
  turn: null,
};

function waitingOf(
  viewer: string | undefined,
  over: IssueDetails,
  read: IssueDecisions,
  statements: IssueCoverage | undefined,
  changes: readonly Comment[]
): string[] {
  return waitingItems({
    asks: over.open_asks ?? [],
    changes,
    coverage: statements,
    decisions: read,
    issue: over,
    replies: undefined,
    viewer,
  })
    .map((item) =>
      item.kind === "decision"
        ? `decision:${item.decision.document?.block_id}`
        : `${item.kind}:${item.id}`
    )
    .sort();
}

const plan = issueDocument("artifact-plan", "plan-md");
const planned: IssueDetails = {
  ...issue,
  artifacts: [spec, plan],
  plan_artifact_id: plan.id,
};

function requirementBlock(id: string): ArtifactBlock {
  return {
    attributes: [],
    from: 0,
    id,
    references: { asks: 0, comments: 0 },
    to: 1,
    token: id,
    type: "requirement",
  };
}

function waitingIn(root: TreeNode): string[] {
  return [
    ...(root.waiting ? [root.id] : []),
    ...root.children.flatMap((child) => waitingIn(child)),
  ];
}

function specDecisions(ids: readonly string[]): string[] {
  return ids.filter((id) => id.startsWith("spec#b-"));
}

function parentsOf(root: TreeNode, id: string): string[] {
  return root.children.flatMap((child) => [
    ...(child.id === id ? [root.id] : []),
    ...parentsOf(child, id),
  ]);
}

function run(text: string): DisplayTree {
  return { text, type: "text" };
}

function paragraph(text: string): DisplayTree {
  return { content: [run(text)], type: "paragraph" };
}

function headingNode(level: number, text: string): DisplayTree {
  return { attrs: { level }, content: [run(text)], type: "heading" };
}

function bulletList(items: readonly string[]): DisplayTree {
  return {
    content: items.map((item) => ({
      attrs: { spread: false },
      content: [paragraph(item)],
      type: "list_item",
    })),
    type: "bullet_list",
  };
}

function decisionNode(blockId: string, content: readonly DisplayTree[]): DisplayTree {
  return { attrs: { blockId }, content: [...content], type: "decision" };
}

function readDecision(
  blockId: string,
  heading: string,
  markdown: string,
  body: readonly DisplayTree[]
): Decision {
  return {
    ...waitingDecision(blockId, []),
    heading,
    text: decisionText(blockId, `## ${heading}\n\n${markdown}`),
    text_tree: {
      content: [decisionNode(blockId, [headingNode(2, heading), ...body])],
      type: "doc",
    },
  };
}

function ownBlocks(row: Decision): DisplayTree[] {
  const reading = row.text_tree?.content;
  const block: DisplayTree | undefined = Array.isArray(reading) ? reading[0] : undefined;
  const content = block?.content;
  return Array.isArray(content) ? content : [];
}

function blockOf(row: Decision): DisplayTree {
  return decisionNode(row.block_id, ownBlocks(row));
}

function specReading(intro: string, nodes: readonly DisplayTree[]): DisplayTree {
  return {
    content: [headingNode(1, "Spec of CORE-1"), paragraph(intro), ...nodes],
    type: "doc",
  };
}

function firstBlockOf(row: Decision): DisplayTree {
  const block = ownBlocks(row).find((node) => node.type !== "heading");
  if (block === undefined) throw new Error(`${row.block_id} holds no block but its headings`);
  return block;
}

function changePlaces(
  rows: readonly Decision[],
  document: DisplayTree
): { chosen: (number | undefined)[]; own: number[] } {
  const text = wordsOf(document);
  const nodes: readonly DisplayTree[] = Array.isArray(document.content) ? document.content : [];
  const chosen = rows.map((row) => {
    const anchor = changeAnchor(entryOf(row), document);
    if (anchor?.occurrence === undefined) return undefined;
    const matches: number[] = [];
    for (let at = text.indexOf(anchor.quote); at !== -1; at = text.indexOf(anchor.quote, at + 1)) {
      matches.push(at);
    }
    return matches[anchor.occurrence];
  });
  const own = rows.map((row) => {
    const block = firstBlockOf(row);
    const at = nodes.findIndex(
      (node) => Array.isArray(node.content) && (node.content as DisplayTree[]).includes(block)
    );
    const holder = nodes[at];
    if (holder === undefined) throw new Error(`the reading holds no block of ${row.block_id}`);
    const inside = holder.content as DisplayTree[];
    const upTo = [
      ...nodes.slice(0, at),
      { ...holder, content: inside.slice(0, inside.indexOf(block) + 1) },
    ];
    return wordsOf({ ...document, content: upTo }).length - wordsOf(block).length;
  });
  return { chosen, own };
}

test("what waits on the reader is their open questions, the review list and their approval requests", () => {
  const counted = waitingOf("alice", issue, decisions, coverage, [change]);
  expect(counted).toEqual(["approval:approve-spec", "decision:listed", "question:mine"]);

  const root = buildIssueTree({ comments: [change], coverage, decisions, issue, viewer: "alice" });
  expect(waitingIn(root)).toEqual(["spec#b-listed", "mine"]);

  const unknown = waitingOf(undefined, issue, decisions, coverage, [change]);
  expect(unknown).toEqual([]);
  expect(waitingIn(buildIssueTree({ comments: [change], coverage, decisions, issue }))).toEqual([]);
});

test("a Change its author deleted leaves its decision on the review list and in the count", () => {
  const deleted: Comment = {
    ...change,
    body: "",
    deleted_at: "2026-11-05T12:00:00Z",
    deleted_by: { id: "alice", kind: "user" },
  };
  const counted = waitingOf("alice", issue, decisions, coverage, [deleted]);
  expect(counted).toEqual([
    "approval:approve-spec",
    "decision:changed",
    "decision:listed",
    "question:mine",
  ]);

  const root = buildIssueTree({ comments: [deleted], coverage, decisions, issue, viewer: "alice" });
  expect(waitingIn(root)).toEqual(["spec#b-listed", "spec#b-changed", "mine"]);
  expect(parentsOf(root, deleted.id)).toEqual(["spec#b-changed"]);
  const node = nodesInOrder(root).find((one) => one.id === deleted.id);
  expect({ deletedAt: node?.deletedAt, text: node?.text }).toEqual({
    deletedAt: "2026-11-05T12:00:00Z",
    text: "Deleted by alice · 2026-11-05T12:00:00Z",
  });
});

test("a decision's document is the one the read names, before the issue read lists its documents", () => {
  const unlisted: IssueDetails = { ...issue, artifacts: [] };
  const asked: DecisionEntry = {
    ...entryOf(waitingDecision("q1", [])),
    answer: "Yes.",
    answer_state: "answered",
    kind: "person",
    node: { id: "ask-1", kind: "ask" },
    question: "The words of changed.",
    ref: `dispatch://${KEY}/ask/ask-1`,
    text: "The words of changed.",
    waiting_review: false,
  };
  const read: IssueDecisions = { ...decisions, entries: [asked, ...(decisions.entries ?? [])] };

  expect(decisionChangeComments(read, [change], unlisted, undefined)).toEqual(
    new Map([[change.id, `dispatch://${KEY}/spec#b-changed`]])
  );
  expect(changeDocumentIds(unlisted, read)).toEqual(new Set([spec.id]));
  const counted = waitingOf("alice", unlisted, read, coverage, [change]).filter((one) =>
    one.startsWith("decision:")
  );
  expect(counted).toEqual(["decision:listed"]);
  const root = buildIssueTree({
    comments: [change],
    coverage,
    decisions: read,
    issue: unlisted,
    viewer: "alice",
  });
  const listed = nodesInOrder(root).find(
    (node) => node.reference === `dispatch://${KEY}/spec#b-listed`
  );
  expect(listed?.source).toEqual({ document: spec.id, id: spec.id, issue: KEY, kind: "artifact" });
});

test("a person's comment on a decision block a person decided asks no change of it", () => {
  const decided: DecisionEntry = {
    ...entryOf(waitingDecision("changed", ["r1"])),
    decided_by: { id: "bob", kind: "person" },
    waiting_review: false,
  };
  const read: IssueDecisions = { ...decisions, entries: [decided] };

  expect(decisionChangeComments(read, [change], issue, undefined)).toEqual(new Map());
  expect(decisionChanges(read, [change], issue, undefined)).toEqual(new Map());
  expect(changeDocumentIds(issue, read)).toEqual(new Set());
  const root = buildIssueTree({
    comments: [change],
    coverage,
    decisions: read,
    issue,
    viewer: "alice",
  });
  const node = nodesInOrder(root).find((one) => one.reference === decided.ref);
  expect({ id: node?.id, state: node?.state }).toEqual({ id: "spec#b-changed", state: undefined });
  expect(parentsOf(root, change.id)).toEqual([root.id]);
});

test("a Change goes under the decision whose block holds its anchor, and the count, which reads no blocks, places it by its quote", () => {
  const worded = (blockId: string, shaped: readonly string[], own: string): Decision => ({
    ...waitingDecision(blockId, shaped),
    text: decisionText(blockId, own),
  });
  const first = worded("d1", [], "## Keep the model pure\n\nKeep the model pure. Draw it once.");
  const second = worded("d2", ["r1"], "## Draw it once\n\nDraw it once.");
  const both = decisionsRead([first, second]);
  const anchor = {
    artifact_id: spec.id,
    block_id: "d2-words",
    mark_id: "c-change",
    orphaned: false,
    quote: "Draw it once.",
    version: 3,
  };
  const moved: Comment = { ...change, anchor, id: "c-change" };
  const placed = (id: string, type: string, from: number, to: number): ArtifactBlock => ({
    attributes: [],
    from,
    id,
    references: { asks: 0, comments: 0 },
    to,
    token: id,
    type,
  });
  const documents: DocumentBlocks[] = [
    {
      artifactId: spec.id,
      blocks: [
        placed("intro", "paragraph", 0, 14),
        placed("d1", "decision", 16, 100),
        placed("d1-heading", "heading", 33, 57),
        placed("d1-words", "paragraph", 59, 95),
        placed("d2", "decision", 102, 156),
        placed("d2-heading", "heading", 119, 135),
        placed("d2-words", "paragraph", 137, 151),
      ],
    },
  ];
  const counted = waitingOf("alice", issue, both, coverage, [moved]).filter((one) =>
    one.startsWith("decision:")
  );
  const root = buildIssueTree({
    comments: [moved],
    coverage,
    decisions: both,
    documents,
    issue,
    viewer: "alice",
  });
  const waitingDecisions = specDecisions(waitingIn(root));

  expect(waitingDecisions).toEqual([]);
  expect(parentsOf(root, moved.id)).toEqual(["spec#b-d2"]);
  expect(decisionChangeComments(both, [moved], issue, documents)).toEqual(
    new Map([["c-change", second.ref]])
  );

  const onBlock: Comment = { ...moved, anchor: { ...anchor, block_id: "d2" } };
  expect(decisionChangeComments(both, [onBlock], issue, documents)).toEqual(
    new Map([["c-change", second.ref]])
  );

  const unplaced: Comment = { ...moved, anchor: { ...anchor, block_id: null } };
  expect(decisionChangeComments(both, [unplaced], issue, documents)).toEqual(
    new Map([["c-change", first.ref]])
  );

  const outside: Comment = { ...moved, anchor: { ...anchor, block_id: "intro" } };
  expect(decisionChangeComments(both, [outside], issue, documents)).toEqual(new Map());

  const unread = buildIssueTree({
    comments: [moved],
    coverage,
    decisions: both,
    issue,
    viewer: "alice",
  });
  expect(specDecisions(waitingIn(unread))).toEqual(["spec#b-d2"]);
  expect(counted).toEqual(["decision:d2"]);
});

test("a tie to a requirement the coverage read does not hold puts no decision on the review list", () => {
  const documents: DocumentBlocks[] = [
    { artifactId: spec.id, blocks: [requirementBlock("r1")] },
    { artifactId: plan.id, blocks: [requirementBlock("p1")] },
  ];
  const tiedToPlan = waitingDecision("planned", ["p1"]);
  const toPlan: Decision = {
    ...tiedToPlan,
    links: (tiedToPlan.links ?? []).map((link) => ({
      ...link,
      to: { ...link.to, id: plan.id, ref: `dispatch://${KEY}/artifact/plan-md#b-p1` },
    })),
  };
  const both = decisionsRead([waitingDecision("listed", ["r1"]), toPlan]);
  const waitingDecisions = (read: IssueCoverage | undefined): string[] =>
    specDecisions(
      waitingIn(
        buildIssueTree({
          ...(read === undefined ? {} : { coverage: read }),
          decisions: both,
          documents,
          issue: planned,
          viewer: "alice",
        })
      )
    );

  const countedDecisions = (read: IssueCoverage | undefined): string[] =>
    waitingOf("alice", planned, both, read, []).filter((one) => one.startsWith("decision:"));

  expect(waitingDecisions(coverage)).toEqual(["spec#b-listed"]);
  expect(countedDecisions(coverage)).toEqual(["decision:listed"]);

  expect(waitingDecisions(undefined)).toEqual([]);
  expect(countedDecisions(undefined)).toEqual([]);
});

test("the count and the tree read a tie by one rule for a statement, whatever address it writes", () => {
  const tiedTo = (blockId: string, block: string, documentId: string, ref: string): Decision => {
    const decision = waitingDecision(blockId, [block]);
    return {
      ...decision,
      links: (decision.links ?? []).map((link) => ({
        ...link,
        to: { ...link.to, id: documentId, ref },
      })),
    };
  };
  const tied = [
    tiedTo("short", "r1", spec.id, `dispatch://${KEY}/spec#b-r1`),
    tiedTo("slugged", "r1", spec.id, `dispatch://${KEY}/artifact/spec#b-r1`),
    tiedTo("unlisted", "r2", spec.id, `dispatch://${KEY}/spec#b-r2`),
    tiedTo("elsewhere", "r1", "artifact-other-spec", "dispatch://ACME-2/spec#b-r1"),
    tiedTo("planned", "p1", plan.id, `dispatch://${KEY}/artifact/plan-md#b-p1`),
  ];
  const reviewed = decisionsRead(tied);
  const documents: DocumentBlocks[] = [
    { artifactId: spec.id, blocks: [requirementBlock("r1"), requirementBlock("r2")] },
    { artifactId: plan.id, blocks: [requirementBlock("p1")] },
  ];
  const root = buildIssueTree({
    coverage,
    decisions: reviewed,
    documents,
    issue: planned,
    viewer: "alice",
  });
  expect(
    nodesInOrder(root)
      .filter(isStatement)
      .map((node) => node.id)
      .sort()
  ).toEqual(["spec#b-r1", "spec#b-r2"]);

  const waitingDecisions = specDecisions(waitingIn(root));
  expect(waitingDecisions).toEqual(["spec#b-short", "spec#b-slugged"]);
  expect(tied).toHaveLength(5);
  for (const decision of tied) {
    const alone = decisionsRead([decision]);
    const counted = waitingOf("alice", planned, alone, coverage, []).filter((one) =>
      one.startsWith("decision:")
    );
    const marked = waitingDecisions.includes(`spec#b-${decision.block_id}`);
    expect(counted.length, decision.block_id).toBe(marked ? 1 : 0);
  }
});

const PLAIN_INTRO = "The decisions this issue made.";

test("a Change of a decision whose first sentence another decision also opens with names its own occurrence", () => {
  const first = readDecision("d1", "Purity", "Keep the model pure.\n\nDraw it once.", [
    paragraph("Keep the model pure."),
    paragraph("Draw it once."),
  ]);
  const second = readDecision("d2", "One read", "Read it from one place.", [
    paragraph("Read it from one place."),
  ]);
  const third = readDecision("d3", "Purity again", "Keep the model pure.\n\nTest it alone.", [
    paragraph("Keep the model pure."),
    paragraph("Test it alone."),
  ]);
  const rows = [first, second, third];
  const blocks = rows.map(blockOf);

  for (const [intro, occurrences] of [
    [PLAIN_INTRO, [0, 0, 1]],
    ["Keep the model pure.", [1, 0, 2]],
  ] as const) {
    const document = specReading(intro, blocks);
    expect(rows.map((row) => changeAnchor(entryOf(row), document))).toEqual([
      { occurrence: occurrences[0], quote: "Keep the model pure." },
      { occurrence: occurrences[1], quote: "Read it from one place." },
      { occurrence: occurrences[2], quote: "Keep the model pure." },
    ]);
    const places = changePlaces(rows, document);
    expect(places.chosen).toEqual(places.own);
  }

  const headingOnly = readDecision("d4", "Heading only", "", []);
  expect(changeAnchor(entryOf(headingOnly), specReading(PLAIN_INTRO, blocks))).toBeUndefined();
});

test("a Change counts the quote's match in the spec's intro above the first decision", () => {
  const first = readDecision("d1", "Purity", "Keep the model pure.", [
    paragraph("Keep the model pure."),
  ]);
  const second = readDecision("d2", "One read", "Read it from one place.", [
    paragraph("Read it from one place."),
  ]);
  const rows = [first, second];
  const document = specReading(
    "Each decision below serves one rule. Keep the model pure.",
    rows.map(blockOf)
  );

  expect(changeAnchor(entryOf(first), document)).toEqual({
    occurrence: 1,
    quote: "Keep the model pure.",
  });
  expect(changeAnchor(entryOf(second), document)).toEqual({
    occurrence: 0,
    quote: "Read it from one place.",
  });
  const places = changePlaces(rows, document);
  expect(places.chosen).toEqual(places.own);
});

test("a Change counts the quote's matches in a replaced decision and in a # section", () => {
  const purity = readDecision("d1", "Purity", "Keep the model pure.\n\n### Why\n\nOne read.", [
    paragraph("Keep the model pure."),
    headingNode(3, "Why"),
    paragraph("One read draws it."),
  ]);
  const firstDraft: Decision = {
    ...readDecision("d2", "Purity, first draft", "Keep the model pure.\n\nDraw it twice.", [
      paragraph("Keep the model pure."),
      paragraph("Draw it twice."),
    ]),
    replaced: true,
  };
  const again = readDecision("d3", "Purity again", "Keep the model pure.\n\nTest it alone.", [
    paragraph("Keep the model pure."),
    paragraph("Test it alone."),
  ]);
  const rows = [purity, firstDraft, again];
  const document = specReading("Each decision below serves one rule. Keep the model pure.", [
    blockOf(purity),
    blockOf(firstDraft),
    headingNode(1, "Appendix"),
    paragraph("Keep the model pure. Every decision above says so."),
    blockOf(again),
  ]);

  expect(rows.map((row) => changeAnchor(entryOf(row), document))).toEqual([
    { occurrence: 1, quote: "Keep the model pure." },
    { occurrence: 2, quote: "Keep the model pure." },
    { occurrence: 4, quote: "Keep the model pure." },
  ]);
  const places = changePlaces(rows, document);
  expect(places.chosen).toEqual(places.own);
});

test("a Change of a decision whose first block is a list counts the same words inside an earlier decision's list item", () => {
  const second = readDecision("d2", "Ship after the hold", "- Hold the deploy.\n- Then ship.", [
    bulletList(["Hold the deploy.", "Then ship."]),
  ]);
  expect(anchorQuote(second)).toBe("Hold the deploy. Then ship.");

  for (const [items, inFirst] of [
    [["Hold the deploy."], 0],
    [["Hold the deploy.", "Then ship."], 1],
  ] as const) {
    const first = readDecision("d1", "Freeze", items.map((item) => `- ${item}`).join("\n"), [
      bulletList(items),
    ]);
    const rows = [first, second];
    for (const [intro, inIntro] of [
      [PLAIN_INTRO, 0],
      ["Hold the deploy. Then ship.", 1],
    ] as const) {
      const document = specReading(intro, rows.map(blockOf));
      expect(changeAnchor(entryOf(second), document)).toEqual({
        occurrence: inIntro + inFirst,
        quote: "Hold the deploy. Then ship.",
      });
      const places = changePlaces(rows, document);
      expect(places.chosen).toEqual(places.own);
    }
  }
});

test("a Change counts a match that starts in the decision's heading and runs into its first block", () => {
  const first = readDecision("d1", "Chant", "go go go go", [paragraph("go go go go")]);
  const second = readDecision("d2", "Ready, set, go", "go go go", [paragraph("go go go")]);
  const rows = [first, second];

  for (const [intro, inIntro] of [
    [PLAIN_INTRO, 0],
    ["go go go", 1],
  ] as const) {
    const document = specReading(intro, rows.map(blockOf));
    expect(changeAnchor(entryOf(second), document)).toEqual({
      occurrence: 3 + inIntro,
      quote: "go go go",
    });
    const places = changePlaces(rows, document);
    expect(places.chosen).toEqual(places.own);
    const alone = specReading(intro, [blockOf(second)]);
    expect(changeAnchor(entryOf(second), alone)).toEqual({
      occurrence: 1 + inIntro,
      quote: "go go go",
    });
  }
});

test("a Change names no occurrence where the spec's reading does not line up with the decisions read", () => {
  const first = readDecision("d1", "Purity", "Keep the model pure.", [
    paragraph("Keep the model pure."),
  ]);
  const second = readDecision("d2", "One read", "Read it from one place.", [
    paragraph("Read it from one place."),
  ]);
  const third = readDecision("d3", "Purity again", "Keep the model pure.\n\nTest it alone.", [
    paragraph("Keep the model pure."),
    paragraph("Test it alone."),
  ]);
  const rows = [first, second, third];
  const intro = "Keep the model pure.";
  const quoteAlone = { quote: "Keep the model pure." };
  const withThird = (thirdBlock: DisplayTree): DisplayTree =>
    specReading(intro, [blockOf(first), blockOf(second), thirdBlock]);

  const whole = withThird(blockOf(third));
  expect(changeAnchor(entryOf(third), whole)).toEqual({
    occurrence: 2,
    quote: "Keep the model pure.",
  });
  const placed = changePlaces(rows, whole);
  expect(placed.chosen).toEqual(placed.own);

  expect(changeAnchor(entryOf(third), undefined)).toStrictEqual(quoteAlone);
  const lacking = specReading(intro, [blockOf(first), blockOf(third)]);
  expect(changeAnchor(entryOf(second), lacking)).toStrictEqual({
    quote: "Read it from one place.",
  });
  expect(changeAnchor(entryOf(third), lacking)).toEqual({
    occurrence: 2,
    quote: "Keep the model pure.",
  });
  const reworded = withThird(
    decisionNode("d3", [
      headingNode(2, "Purity again"),
      paragraph("Keep the model simple."),
      paragraph("Test it alone."),
    ])
  );
  expect(changeAnchor(entryOf(third), reworded)).toStrictEqual(quoteAlone);
  const elsewhere = withThird(
    decisionNode("d4", [
      headingNode(2, "Purity again"),
      paragraph("Keep the model pure."),
      paragraph("Test it alone."),
    ])
  );
  expect(changeAnchor(entryOf(third), elsewhere)).toStrictEqual(quoteAlone);
  const renamed = withThird(
    decisionNode("d3", [
      headingNode(2, "Purity, again"),
      paragraph("Keep the model pure."),
      paragraph("Test it alone."),
    ])
  );
  expect(changeAnchor(entryOf(third), renamed)).toEqual({
    occurrence: 2,
    quote: "Keep the model pure.",
  });

  const underWhy = readDecision("d3", "Purity again", "### Why\n\nKeep the model pure.", [
    headingNode(3, "Why"),
    paragraph("Keep the model pure."),
  ]);
  expect(anchorQuote(underWhy)).toBe("Keep the model pure.");
  const below = withThird(blockOf(underWhy));
  expect(changeAnchor(entryOf(underWhy), below)).toEqual({
    occurrence: 2,
    quote: "Keep the model pure.",
  });
  const places = changePlaces([first, second, underWhy], below);
  expect(places.chosen).toEqual(places.own);
});

const PURITY_DOCUMENT = specReading("Keep the model pure.", [
  decisionNode("d1", [headingNode(2, "Purity"), paragraph("Keep the model pure.")]),
  decisionNode("d2", [
    headingNode(2, "Purity again"),
    paragraph("Keep the model pure."),
    paragraph("Test it alone."),
  ]),
]);

test("a Change of a decision read with no reading is read by its stored text's reading, so its quote is its words and names its occurrence where a read reading's would", () => {
  const worded = (blockId: string, heading: string, own: string): Decision => ({
    ...waitingDecision(blockId, []),
    heading,
    text: decisionText(blockId, own),
  });
  const first = worded("d1", "Purity", "## Purity\n\nKeep the model pure.");
  const second = worded(
    "d2",
    "Purity again",
    "## Purity again\n\nKeep the model pure.\n\nTest it alone."
  );
  const rows = [first, second];

  expect(rows.map((row) => changeAnchor(entryOf(row), PURITY_DOCUMENT))).toEqual([
    { occurrence: 1, quote: "Keep the model pure." },
    { occurrence: 2, quote: "Keep the model pure." },
  ]);

  const marked = worded("d1", "Purity", "## Purity\n\n**Keep** the model pure.");
  expect(anchorQuote(marked)).toBe("Keep the model pure.");
  const strong = specReading(PLAIN_INTRO, [
    decisionNode("d1", [
      headingNode(2, "Purity"),
      {
        content: [
          { marks: [{ type: "strong" }], text: "Keep", type: "text" },
          run(" the model pure."),
        ],
        type: "paragraph",
      },
    ]),
  ]);
  expect(changeAnchor(entryOf(marked), strong)).toStrictEqual({
    occurrence: 0,
    quote: "Keep the model pure.",
  });
});

test("a decision whose reading holds no blocks is read by its stored markdown", () => {
  const worded = (blockId: string, heading: string, own: string): Decision => ({
    ...waitingDecision(blockId, []),
    heading,
    text: decisionText(blockId, own),
    text_tree: { type: "doc" },
  });
  const first = worded("d1", "Purity", "## Purity\n\nKeep the model pure.");
  const second = worded(
    "d2",
    "Purity again",
    "## Purity again\n\nKeep the model pure.\n\nTest it alone."
  );
  const rows = [first, second];

  expect(anchorQuote(first)).toBe("Keep the model pure.");
  expect(rows.map((row) => changeAnchor(entryOf(row), PURITY_DOCUMENT))).toEqual([
    { occurrence: 1, quote: "Keep the model pure." },
    { occurrence: 2, quote: "Keep the model pure." },
  ]);
  const quoted: Comment = {
    ...change,
    anchor: {
      artifact_id: spec.id,
      block_id: null,
      mark_id: "c-quoted",
      orphaned: false,
      quote: "Keep the model pure.",
      version: 3,
    },
    id: "c-quoted",
  };
  expect(decisionChangeComments(decisionsRead(rows), [quoted], issue, undefined)).toEqual(
    new Map([["c-quoted", first.ref]])
  );
});
