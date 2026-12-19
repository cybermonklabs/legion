import { beforeAll, expect, test } from "bun:test";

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
} from "../../api/types";
import { waitingItems } from "../dashboard/useWaitingItems";
import { anchorQuote, changeAnchor } from "../decision-card/change-anchor";
import { forgetStoredTextReader, loadStoredTextReader } from "../refs/display-reading";
import { wordsOf } from "../refs/tree-fragment";
import { changeDocumentIds, decisionChangeComments, decisionChanges } from "./decision-review";
import { buildIssueTree, type DocumentBlocks, isStatement, type TreeNode } from "./issue-tree";
import { nodesInOrder } from "./tree-keys";

/**
 * What waits on the reader, read two ways from the same reads: the header's count, which is the
 * number of Dashboard's items (`features/dashboard/useWaitingItems.ts`'s `waitingItems`,
 * dispatch://INFRA-5702/spec#b-r-header-count), and the tree's own `waiting` on each node. Where
 * the tree reads no more than the count, the two must agree: else the count counts a node the tree
 * does not mark as waiting, or the tree marks one the count leaves out. The count reads no block of
 * the spec, so where the tree reads its blocks, it can place a Change by the block its anchor
 * names where the count places it by its quote: one case below pins that difference. Dashboard's
 * other kinds - a stale approval and a thread - are no node the tree marks, and
 * `features/dashboard/waiting-items.test.ts` reads them.
 *
 * An agent's decision is a `decision` block of the issue's spec (`decisionread`): the decisions
 * read names it by that block's address and answers its text as that one block, and a Change of
 * it is a comment anchored in the spec.
 */

// A decision the read sent no reading of is read by the stored-text reader, which loads lazily,
// and most decisions here carry none; the rows run in random order, so the file loads the reader
// before its first row, whichever row that is.
beforeAll(async () => {
  await loadStoredTextReader();
});

const KEY = "CORE-1";

/** One open ask as the issue read carries it. */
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

/** One open ask of the issue, waiting on the person `person`. */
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
  referenced_by_count: 0,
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

/** A decision's text as the decisions read answers it: its one `decision` block of the spec,
 *  `own` the block's content (`decisionread`'s words, the block rendered alone). */
function decisionText(blockId: string, own: string): string {
  return `:::decision{#${blockId}}\n${own}\n:::\n`;
}

/** An agent's decision of the spec that waits for a person's review, tied to the statements
 *  `shaped`. */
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

/** The entry the decisions read answers beside the agent's decision `decision` of the spec
 *  (`api/decisions.go`'s `decisionEntry`): the block node that holds it, the spec's block it
 *  stands at, and the members the read takes from that node, each null where an agent's decision
 *  holds none. */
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

/** The decisions read over `rows`, as this build's server answers it: an entry of the store for
 *  each (`entries`), which is all the count reads of it, so the old `decisions` member holds none
 *  of them, and no decisions document, which is retired. */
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

/** The Change a person asked of the decision `changed`, after its words last changed: anchored
 *  in the spec, in the decision's paragraph. */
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

/** What waits on the reader by Dashboard's rule, which the header's count counts
 *  (`waitingItems`): over the issue's open asks and the decisions, the coverage and the Changes
 *  the tree reads, with no blocks read, as the count reads none. Each item as `<kind>:<id>`, in
 *  the order of their names. */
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
    .map((item) => `${item.kind}:${item.id}`)
    .sort();
}

/** The issue's plan, whose `requirement` blocks no coverage row holds, and the issue with it. */
const plan = issueDocument("artifact-plan", "plan-md");
const planned: IssueDetails = {
  ...issue,
  artifacts: [spec, plan],
  plan_artifact_id: plan.id,
};

/** A `requirement` block of a document, as the blocks read answers it. */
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

/** The id of every node of `root` that waits on the reader. */
function waitingIn(root: TreeNode): string[] {
  return [
    ...(root.waiting ? [root.id] : []),
    ...root.children.flatMap((child) => waitingIn(child)),
  ];
}

/** The id of every decision of the spec among `ids`: the node of a block of the spec. */
function specDecisions(ids: readonly string[]): string[] {
  return ids.filter((id) => id.startsWith("spec#b-"));
}

/** The id of each node of `root` that a placement of the node `id` sits under. */
function parentsOf(root: TreeNode, id: string): string[] {
  return root.children.flatMap((child) => [
    ...(child.id === id ? [root.id] : []),
    ...parentsOf(child, id),
  ]);
}

/** A run of text of a reading (`Decision.text_tree`), as the server writes one. */
function run(text: string): DisplayTree {
  return { text, type: "text" };
}

/** A paragraph of a reading, holding `text`. */
function paragraph(text: string): DisplayTree {
  return { content: [run(text)], type: "paragraph" };
}

/** A heading of a reading, of level `level`, holding `text`. */
function headingNode(level: number, text: string): DisplayTree {
  return { attrs: { level }, content: [run(text)], type: "heading" };
}

/** A bullet list of a reading, each item one paragraph holding its words. */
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

/** A `decision` block of a reading, of id `blockId`, holding `content`. */
function decisionNode(blockId: string, content: readonly DisplayTree[]): DisplayTree {
  return { attrs: { blockId }, content: [...content], type: "decision" };
}

/** A decision whose block's content is the heading `heading` and then `markdown`, with the
 *  server's reading of it (`text_tree`): its one `decision` block, holding the heading and then
 *  the blocks `body`. */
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

/** The blocks of `row`'s own content, as its reading holds them inside its `decision` block. */
function ownBlocks(row: Decision): DisplayTree[] {
  const reading = row.text_tree?.content;
  const block: DisplayTree | undefined = Array.isArray(reading) ? reading[0] : undefined;
  const content = block?.content;
  return Array.isArray(content) ? content : [];
}

/** The `decision` block `row` adds to the reading of the whole spec: its own block, holding the
 *  very nodes of its own reading, so `changePlaces` finds its first block among them. */
function blockOf(row: Decision): DisplayTree {
  return decisionNode(row.block_id, ownBlocks(row));
}

/** The server's reading of the whole spec (`markdown_tree` of its text read): its title, the
 *  paragraph `intro` below it, then `nodes`. */
function specReading(intro: string, nodes: readonly DisplayTree[]): DisplayTree {
  return {
    content: [headingNode(1, "Spec of CORE-1"), paragraph(intro), ...nodes],
    type: "doc",
  };
}

/** The first block of `row`'s own content that is no heading: the block a Change of it quotes. */
function firstBlockOf(row: Decision): DisplayTree {
  const block = ownBlocks(row).find((node) => node.type !== "heading");
  if (block === undefined) throw new Error(`${row.block_id} holds no block but its headings`);
  return block;
}

/** Where the server puts a Change of each of `rows` written with the anchor `changeAnchor` gives
 *  it over `document`, the reading of the whole spec (`chosen`), and where that row's own first
 *  block that is no heading starts (`own`), both in the document's text as `pmdoc.FindQuote`
 *  reads it: the words of `document`. The server lists every match of the quote, overlapping
 *  ones included, and takes the one the occurrence names; an anchor with no occurrence chooses
 *  nothing here. A row's first block is a child of its `decision` block among `document`'s own
 *  top-level nodes (`blockOf`), and its words are the last of the document's words up to and
 *  including it. */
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

// R7, R13, R35: what waits on the reader is each open question whose
// turn is theirs, each decision of the review list - an agent's decision that waits, that a tie
// names a statement for, and that the reader has not asked to change since it changed - and each
// open approval request whose turn is theirs. The tree marks the same question and the same
// decision; an approval request is no node of it. While the login is not known, nothing waits.
test("what waits on the reader is their open questions, the review list and their approval requests", () => {
  const counted = waitingOf("alice", issue, decisions, coverage, [change]);
  expect(counted).toEqual(["approval:approve-spec", "decision:listed", "question:mine"]);

  const root = buildIssueTree({ comments: [change], coverage, decisions, issue, viewer: "alice" });
  // The decisions no question holds are drawn above the conversation (`ROOT_ORDER`).
  expect(waitingIn(root)).toEqual(["spec#b-listed", "mine"]);

  const unknown = waitingOf(undefined, issue, decisions, coverage, [change]);
  expect(unknown).toEqual([]);
  expect(waitingIn(buildIssueTree({ comments: [change], coverage, decisions, issue }))).toEqual([]);
});

// R7 and R13, and R3 of dispatch://INFRA-1523: a Change its author deleted asks nothing any
// more, so the decision it was asked of is back on the review list and in the header's count,
// in the tree as in the count. The deleted Change keeps its place under that decision, drawn as
// the deleted line, and holds no word of what it asked.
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

// The decisions read names the document each decision's block stands in
// (`DecisionEntry.document`), and every reader takes it there, whether or not the issue read lists
// the issue's documents yet: the Change of `changed` is placed under it, so the count counts
// `listed` alone, the header and the Decisions filter read that document's comments or blocks, and
// the tree reads the decision's words against it. An answered ask's entry names the document its
// block stands in too, and takes no Change, though its words hold the Change's quote.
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

  expect(decisionChangeComments(read, [change], unlisted, undefined).placed).toEqual(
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
  expect(listed?.source).toEqual({ id: spec.id, issue: KEY, kind: "artifact" });
});

// A `decision` block whose `decided_by` names a person is that person's own decision, which the
// Decisions tab lists under "Your decisions" (`isPersonDecision`): a person's comment on its words
// is no Change of it. The tree draws the decision as no change asked of it, never as waiting on its
// agent, and the comment stands as a turn of the conversation, not under the decision; the
// Decisions filter, which reads `decisionChanges`, holds no change for it either.
test("a person's comment on a decision block a person decided asks no change of it", () => {
  const decided: DecisionEntry = {
    ...entryOf(waitingDecision("changed", ["r1"])),
    decided_by: { id: "bob", kind: "person" },
    waiting_review: false,
  };
  const read: IssueDecisions = { ...decisions, entries: [decided] };

  expect(decisionChangeComments(read, [change], issue, undefined).placed).toEqual(new Map());
  expect(decisionChanges(read, [change], issue, undefined).changes).toEqual(new Map());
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

// R3, R7 and R13: a Change belongs to the decision whose block of the spec holds the block the
// person wrote it in (`Anchor.block_id`), though another decision holds its words too: the
// server names the lowest block holding the quote that carries an id, the decision's paragraph
// or, where that carries none, the decision's own block. Here the first decision holds the
// second's words and is tied to no statement, so it is on no review list, and the Change is
// written in the second's paragraph: the tree, which reads the spec's blocks, puts it under the
// second, which then waits on its agent, and nothing waits on the reader there. Where the anchor
// stores no block, or no blocks are read, the quote alone decides: the first decision whose words
// hold it. A block no decision's block holds - the spec's own paragraph - belongs to no decision,
// and a Change written there is none. The header's count reads no blocks
// (dispatch://INFRA-5702/spec#b-r-header-count: a Change is matched by its anchor as
// `decision-review.ts` matches it with no blocks read), so it counts the second as waiting, as the
// tree does with no blocks read.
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
  // The spec's blocks in their order, as the blocks read answers them: its own paragraph, then
  // each decision's block, and inside each the heading and the paragraph it holds, whose markdown
  // ranges lie inside the decision's.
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
  expect(decisionChangeComments(both, [moved], issue, documents).placed).toEqual(
    new Map([["c-change", second.ref]])
  );

  const onBlock: Comment = { ...moved, anchor: { ...anchor, block_id: "d2" } };
  expect(decisionChangeComments(both, [onBlock], issue, documents).placed).toEqual(
    new Map([["c-change", second.ref]])
  );

  const unplaced: Comment = { ...moved, anchor: { ...anchor, block_id: null } };
  expect(decisionChangeComments(both, [unplaced], issue, documents).placed).toEqual(
    new Map([["c-change", first.ref]])
  );

  const outside: Comment = { ...moved, anchor: { ...anchor, block_id: "intro" } };
  expect(decisionChangeComments(both, [outside], issue, documents).placed).toEqual(new Map());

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

// R3, R7 and R13: a decision the read sent no reading of is read by the stored-text reader, which
// loads lazily, and a Change is matched to the decision whose words hold its quote. Until the
// reader has loaded, the decision a Change asks to change is not known, so the Change is placed
// under no decision and is drawn where any other comment of the issue is; once it has loaded, the
// Change goes under the decision it changes.
test("a Change of a decision with no reading is placed under no decision until the stored-text reader has loaded", async () => {
  forgetStoredTextReader();
  const changed = waitingDecision("changed", ["r1"]);
  const read = decisionsRead([changed]);
  const reads = { comments: [change], coverage, decisions: read, issue, viewer: "alice" };
  try {
    expect(decisionChangeComments(read, [change], issue, undefined).placed).toEqual(new Map());
    const before = buildIssueTree(reads);
    expect(parentsOf(before, change.id)).toEqual([before.id]);
    await loadStoredTextReader();
    expect(decisionChangeComments(read, [change], issue, undefined).placed).toEqual(
      new Map([[change.id, changed.ref]])
    );
    expect(parentsOf(buildIssueTree(reads), change.id)).toEqual(["spec#b-changed"]);
  } finally {
    await loadStoredTextReader();
  }
});

// R3, R7 and R13, and `decision-review.ts`'s rule for a decision not read yet: once the
// stored-text reader's chunk has failed to load, which is kept for the life of the page, a
// decision the read sent no reading of is never read. It stays unread: a Change of it is placed
// under no decision, and neither the tree nor the count counts the decision waiting.
test("a decision with no reading stays unread after the stored-text reader failed to load", async () => {
  forgetStoredTextReader();
  const changed = waitingDecision("changed", ["r1"]);
  const read = decisionsRead([changed]);
  const reads = { comments: [change], coverage, decisions: read, issue, viewer: "alice" };
  try {
    await loadStoredTextReader(() => Promise.reject(new Error("the reader chunk did not load")));
    const review = decisionChangeComments(read, [change], issue, undefined);
    expect(review.placed).toEqual(new Map());
    expect([...review.unread]).toEqual([changed.ref]);
    const root = buildIssueTree(reads);
    expect(parentsOf(root, change.id)).toEqual([root.id]);
    expect(specDecisions(waitingIn(root))).toEqual([]);
    expect(
      waitingOf("alice", issue, read, coverage, [change]).filter((one) =>
        one.startsWith("decision:")
      )
    ).toEqual([]);
  } finally {
    forgetStoredTextReader();
    await loadStoredTextReader();
  }
});

// R7, R13 and R35: a statement is a requirement the coverage read holds, as the header's count is
// handed the statements. A decision tied only to a `requirement` block of the plan, which no
// coverage row holds, is on no review list; nor is one tied to the spec's `r1` while the coverage
// read has not answered, though the spec's blocks read has drawn that block already. The tree
// marks neither and the count counts neither, and the decision tied to `r1` once the coverage
// read holds it waits, in the tree as in the count.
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

  /** The decisions the count counts, under the coverage read `read`. */
  const countedDecisions = (read: IssueCoverage | undefined): string[] =>
    waitingOf("alice", planned, both, read, []).filter((one) => one.startsWith("decision:"));

  expect(waitingDecisions(coverage)).toEqual(["spec#b-listed"]);
  expect(countedDecisions(coverage)).toEqual(["decision:listed"]);

  expect(waitingDecisions(undefined)).toEqual([]);
  expect(countedDecisions(undefined)).toEqual([]);
});

// R7, R13 and R35: the count and the tree read a tie by one rule for a statement
// (`coverageStatements`), whatever address the tie writes. A tie to the spec's `r1`, which the
// coverage read holds, puts its decision on the review list whether it writes the block short
// (`spec#b-r1`) or by the spec's own slug. A tie to the spec's `r2` puts it on none: the spec's
// blocks read drew `r2` as a `requirement` block, whose row is a statement as `r1`'s is, but the
// coverage read does not hold it. Nor does a tie to another issue's `r1`, or one to a
// `requirement` block of the plan. Each decision waits on the reader in the tree where the count
// counts it, and nowhere else.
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

/** An intro of the spec that holds none of the quotes below. */
const PLAIN_INTRO = "The decisions this issue made.";

// A Change is a comment anchored to the decision's first
// block that is no heading, and the server refuses a quote that matches more than one place in
// the spec unless the write names which one. Here the first and the third decision open with the
// same sentence: each Change names the occurrence that is its own block's, counted over the whole
// spec, and the server, choosing among the quote's matches as `pmdoc.FindQuote` does, puts each
// Change on its own decision's block. Where the spec's intro quotes that sentence too, the
// intro's match comes first and moves both decisions' occurrences up by one. An occurrence of 0
// for every decision would put the third's Change on the first decision. A decision whose heading
// is all it holds has no block to anchor a Change to.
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

// The server counts a quote's places over the
// whole spec, the text above its first decision included, which no row of the decisions read
// holds. Here the intro quotes the first decision's opening sentence at the end of its own words:
// that is the quote's first match, so the first decision's own block is its second, occurrence 1.
// A count that began at the first decision's block would name 0, and the server would put the
// Change on the intro, outside every decision.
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

// The server counts over the whole document, a replaced decision's block and a `#` section of
// the spec included. Here "Purity" opens with "Keep the model pure." and holds a `### Why` of its
// own; "Purity, first draft", replaced, opens with it too; a `#` section after it quotes it; and
// "Purity again", after that section, opens with it as well. With the intro quoting it, the three
// decisions name occurrences 1, 2 and 4, the `#` section's match being the fourth, and the server
// puts each Change on its own decision's block.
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

// The server's text holds one space between two list items
// (`buildFlattenedText`), so a decision whose first block that is no heading is a list is quoted
// by the list's words, its items one space apart, and the same words in an earlier decision's list
// are a match above it. The second decision's list holds "Hold the deploy." and "Then ship.":
// where the first decision's list holds only "Hold the deploy.", the quote matches nowhere in it;
// where it holds both items, the quote matches there first and the occurrence is one more. An
// intro quoting the list's words adds one more again. Either way the server puts the Change on
// the second decision's list.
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

// The server lists every match of a quote, overlapping ones
// included (`findAll`), so a match that starts in a decision's heading and runs into its first
// block is listed before the block's own. The second decision's heading ends with "go" and its
// first paragraph is "go go go": its words, "Ready, set, go go go go", hold the quote where the
// heading's "go" starts and again at the paragraph, and the first decision's "go go go go" holds
// it twice more, overlapping. The paragraph's own match is the fourth, occurrence 3; in a spec
// holding no decision above it, the second. An intro of "go go go" adds one match above each.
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

// The occurrence is counted only where the spec's reading lines up with the decisions read: the
// reading holds the decision's own `decision` block, found by its id wherever it stands, and that
// block's first child that is no heading reads as the quote. Where the reading is not in hand, or
// is of another version than the read - one that lacks the decision's block, or whose block opens
// with other words - the anchor is the quote alone: the server anchors it where the quote stands
// once and refuses it where the quote stands more than once, rather than land it on another
// place. Since the block is found by its id, what else the reading holds or lacks moves nothing:
// a decision whose block is there names its occurrence though another decision's is missing,
// though its heading reads otherwise, and though a sub-heading stands above its first block.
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

/** The reading of a spec whose intro quotes "Keep the model pure.", and whose decisions "Purity"
 *  and "Purity again" each open with it. */
const PURITY_DOCUMENT = specReading("Keep the model pure.", [
  decisionNode("d1", [headingNode(2, "Purity"), paragraph("Keep the model pure.")]),
  decisionNode("d2", [
    headingNode(2, "Purity again"),
    paragraph("Keep the model pure."),
    paragraph("Test it alone."),
  ]),
]);

// A Change's occurrence, from a pod of the build before during a rolling deploy, whose read sends
// no reading of a decision's text: the decision is then read by the reading of its own stored
// words (`storedReading`), its block's content with the lines that open and close it left out, so
// the quote is the words of its first block that is no heading (`anchorQuote`), and the count
// still comes from the spec's reading. The two decisions opening with the paragraph name its
// places after the intro's. A paragraph whose markdown holds markup - `**` - quotes its words, not
// its markdown, so the spec's reading lines up with it and its anchor names its occurrence, as a
// read reading's would.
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

// One rule reads a decision for a Change: a reading that holds no blocks - a `text_tree` with no
// `content` - is no reading, so the decision is read by its stored words' reading
// (`storedReading`). Its quote is then the words of its first paragraph, which the spec's reading
// lines up with here, and a Change quoting its words is placed on it. Read as the blockless
// reading's words, which are none, the decision would hold no block to quote, and a Change quoting
// the first decision's words would be placed on none.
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
  expect(decisionChangeComments(decisionsRead(rows), [quoted], issue, undefined).placed).toEqual(
    new Map([["c-quoted", first.ref]])
  );
});
