import type { Actor, DecisionEntry, DisplayTree, IssueChild } from "../../api/types";
import { isDecisionEntry } from "../issue/decision-entries";
import { decisionBlockOf } from "../issue/decision-text";
import { parseNodeReference } from "../refs/routes";
import type { TextSource } from "../refs/text-references";
import { checkFacts, resultFacts } from "./check-node-facts";
import type {
  IssueTreeReads,
  NodeAnswer,
  NodeChip,
  NodeCounts,
  NodeFact,
  NodeOption,
} from "./issue-tree";
import {
  coverageGapKind,
  type DecisionState,
  type GapKind,
  type NodeState,
  type NodeType,
} from "./node-words";
import { decisionNodeId, outlineDrafts } from "./outline-core";
import { blockNodeId } from "./statement-rules";
import type { TreeContext } from "./target-naming";

/**
 * Mounted enrichment of the canonical drafts from `outline-core.ts`.
 * The shared rules determine every node, its words, identities, chips and placement. This
 * adapter adds check/result facts, gap detection and decision rendering metadata; none changes
 * which rows or names early registration selects.
 */

/** One node as it is being built: a `TreeNode`'s own fields, plus where the model placed it. */
export interface Draft {
  /** When it was made, where its read records one (`TreeNode.at`). */
  at?: string;
  author?: Actor;
  /** A person's answer to this ask, which the ask's own row and body draw (`TreeNode.answer`). */
  answer?: NodeAnswer;
  chips: NodeChip[];
  /** What the coverage read counts for a requirement it holds (`addRequirements`); absent on
   *  every other draft, a statement of the spec drawn before that read answers among them. */
  counts?: NodeCounts;
  /** Whether this decision is a `decision` block whose row holds it whole
   *  (`TreeNode.decisionBlock`): set by `addDecisions` where the decisions read sent the reading
   *  as that one block, and by `addDocumentBlocks` on every `decision` block of a document. */
  decisionBlock?: true;
  /** When its author deleted this comment or message (`TreeNode.deletedAt`). */
  deletedAt?: string;
  /** Who deleted it, where the read names them (`TreeNode.deletedBy`). */
  deletedBy?: Actor;
  /** When its author last replaced this comment's or message's body (`TreeNode.editedAt`). */
  editedAt?: string;
  /** What the node's body draws under its text (`check-node-facts.ts`). */
  facts: NodeFact[];
  gaps: GapKind[];
  readonly id: string;
  /** The child issue this node is, as the issue read carries it (`TreeNode.child`). */
  child?: IssueChild;
  /** The person who kept this decision as it reads now (`TreeNode.keptBy`). */
  keptBy?: Actor;
  /** Whether this ask takes more than one of its options (`TreeNode.multiple`). */
  multiple?: true;
  /** The choices an ask offers (`TreeNode.options`). */
  options?: NodeOption[];
  order: number;
  /** The nodes this one sits under, in the order the model placed them: the first is where it is
   *  edited, every other a transclusion. `[]` is "under the issue". */
  parents: string[];
  /** What each `block[]` attribute of the block this node is points at, by the attribute's own
   *  name; empty for a node that is no block. */
  pointers: Readonly<Record<string, readonly string[]>>;
  question: boolean;
  reference?: string;
  replaced: boolean;
  /** The record `text` is, where the draft's read names one (`TreeNode.source`). */
  source?: TextSource;
  /** How it stands, for a type the model gives a state (`TreeNode.state`); absent on a check
   *  block of any document but the issue's Verification document (`addDocumentBlocks`). */
  state?: NodeState;
  /** Whether this requirement is a statement (`TreeNode.statement`): a `requirement` block of the
   *  issue's spec (`addDocumentBlocks`) or a requirement the coverage read holds
   *  (`addRequirements`). Absent on every other draft. */
  statement?: true;
  text: string;
  /** The server's reading of `text`, where the draft's read sends one (`TreeNode.tree`). */
  tree?: DisplayTree;
  type: NodeType;
  /** Whether the model marks this decision unsure: its `uncertainty` is `high`. */
  unsure?: true;
  /** Whether this node waits on the reader: a decision in their review list (`inReviewList`),
   *  or an open question whose turn is the reader's own (`waiting_on_person`). */
  waiting: boolean;
}

/** The mounted drafts: canonical placement followed by feature-only enrichment. */
export function treeDrafts(reads: IssueTreeReads, context: TreeContext): Map<string, Draft> {
  const { asks, changes, drafts } = outlineDrafts(reads, context);
  for (const document of reads.documents ?? []) {
    const slug = context.slugOf(document.artifactId);
    if (slug === undefined) continue;
    for (const block of document.blocks) {
      const draft = drafts.get(blockNodeId(slug, block.id));
      if (block.type === "decision" && draft?.type === "decision") draft.decisionBlock = true;
    }
  }
  for (const decision of (reads.decisions?.entries ?? []).filter(isDecisionEntry)) {
    if (decision.kind === "person") continue;
    const id = decisionNodeId(decision, context, asks);
    const draft = id === undefined ? undefined : drafts.get(id);
    if (draft === undefined) continue;
    delete draft.decisionBlock;
    if (decisionBlockOf(decision.text_tree) !== undefined) draft.decisionBlock = true;
    draft.state = decisionState(decision, changes.has(decision.ref));
    delete draft.unsure;
    if (decision.uncertainty === "high") draft.unsure = true;
  }
  enrichRequirements(drafts, reads, context, asks);
  for (const check of reads.results?.checks ?? []) {
    const slug = context.slugOf(check.artifact_id);
    if (slug === undefined) continue;
    const draft = drafts.get(blockNodeId(slug, check.block_id));
    if (draft !== undefined) draft.facts = checkFacts(check);
    for (const result of check.results ?? []) {
      const row = drafts.get(result.id);
      if (row !== undefined) row.facts = resultFacts(result);
    }
  }
  serveGaps(drafts, reads, context);
  return drafts;
}

/** Coverage and shaper gaps do not determine placement or selected names. */
function enrichRequirements(
  drafts: Map<string, Draft>,
  reads: IssueTreeReads,
  context: TreeContext,
  asks: ReadonlyMap<string, string>
): void {
  // The node of every decision whose links name each requirement, by the requirement's node id:
  // the node `addDecisions` draws it as, a person's decision its answered ask's
  // (`decisionNodeId`). A decision the tree addresses no node for is one `addDecisions` draws
  // nothing for either.
  const shapers = new Map<string, Set<string>>();
  for (const decision of (reads.decisions?.entries ?? []).filter(isDecisionEntry)) {
    const shaper = decisionNodeId(decision, context, asks);
    if (shaper === undefined) continue;
    for (const link of decision.shaped ?? []) {
      const shaped = link.to.ref === undefined ? undefined : context.nodeIdOf(link.to.ref);
      if (shaped === undefined) continue;
      const held = shapers.get(shaped);
      if (held === undefined) shapers.set(shaped, new Set([shaper]));
      else held.add(shaper);
    }
  }
  for (const requirement of reads.coverage?.requirements ?? []) {
    const id = blockNodeId(context.specSlug, requirement.block_id);
    const draft = drafts.get(id);
    if (draft === undefined) continue;
    const origin = context.nodeIdOf(draft.pointers.from?.[0] ?? "");
    draft.gaps = requirementGaps(requirement.gaps ?? [], origin, shapers.get(id));
  }
}

/** The gaps on one requirement: the one the coverage read carries that the page draws, and
 *  `shaped_disagreement` where the requirement has an origin and a decision that links to it
 *  (`shapers`, each by its node id) is not that origin. */
function requirementGaps(
  coverage: readonly string[],
  origin: string | undefined,
  shapers: ReadonlySet<string> | undefined
): GapKind[] {
  const gaps = coverage.flatMap((line): GapKind[] => {
    const kind = coverageGapKind(line);
    return kind === undefined ? [] : [kind];
  });
  if (origin !== undefined && [...(shapers ?? [])].some((shaper) => shaper !== origin)) {
    gaps.push("shaped_disagreement");
  }
  return gaps;
}

/**
 * Gap detection for checks and tasks after `outline-core.ts` places them and selects their
 * needs chips. This pass changes only gaps, never placement or names.
 *
 * Three of the chain's gaps are read here, from the pointers this pass already resolves (R10):
 *
 * - **A check that names nothing it serves** (`serves_nothing`). A check is there to prove a
 *   statement, so a check whose `serves` names no target at all stands under the issue with
 *   nothing to prove. Only a check that draws a state carries it (`outline-core.ts`'s `isCheck`),
 *   one of the Verification document or of the results read: a `check` block of any other
 *   document is a block and nothing more. The gap is read only where the page holds the check's
 *   own block, whose attributes its pointers are: a check the results read answers for before
 *   its block arrives holds no pointers yet, which is no `serves` left empty.
 * - **A citation whose target is no statement** (`serves_not_requirement`). `serves` points
 *   only at a requirement (`packages/envoy/internal/dispatch/pmdoc/schema/blocks.json:81-84`),
 *   and the write that introduces one is refused where it does not
 *   (`pmdoc.CheckBlockPointers`). A target retyped after that write leaves the citation naming
 *   a node of another kind, which the drafts hold the type of, and a `requirement` block of a
 *   document other than the spec is a requirement and no statement. A target deleted after it,
 *   such as a requirement taken out of the spec, leaves the citation naming nothing, which the
 *   page can tell only of a document whose blocks it holds: the spec, the plan and the
 *   Verification document (`outline-core.ts`'s `treeDocumentIds`), whose blocks
 *   arrive in `IssueTreeReads.documents`. A target of this issue that no draft answers to is
 *   therefore no statement once the blocks of the document it names are held, and no such
 *   citation while they are out: `useIssueTree` hands each document in with no blocks until
 *   its read answers, and a refused read too, so a document is held where it holds a block. A
 *   target in any other document of this issue is no such citation either, since the page
 *   reads no blocks of it, and nor is a reference this issue does not address (`nodeIdOf`):
 *   the page cannot tell it from a statement of an issue above, which a check serves. The
 *   gap's words say what each of these is: not a statement.
 * - **A plan task nobody asked for** (`nobody_asked`). A task naming no requirement it serves
 *   and no declaration it attempts is work no reason stands behind. `attempts` is the route of
 *   the planned declarations read, read from the same `block[]` attributes as every other
 *   pointer, so the day that read lands this pass reads it and nothing else changes. A check is
 *   held to the first gap above and never to this one: it attempts no declaration at all.
 *
 * A check or a plan task whose every target is a statement carries none of these gaps.
 */
function serveGaps(drafts: Map<string, Draft>, reads: IssueTreeReads, context: TreeContext): void {
  // The slug of each document whose blocks the page holds, and the node id of each block it
  // holds, a block of no node type included.
  const heldDocuments = new Set<string>();
  const heldBlocks = new Set<string>();
  for (const document of reads.documents ?? []) {
    const slug = context.slugOf(document.artifactId);
    if (slug === undefined || document.blocks.length === 0) continue;
    heldDocuments.add(slug);
    for (const block of document.blocks) heldBlocks.add(blockNodeId(slug, block.id));
  }
  // Whether `reference`, which names the node `id` where this issue addresses it, names a target
  // of this issue that is no statement: a node of another kind, or nothing at all in a document
  // whose blocks the page holds.
  const namesNoStatement = (reference: string, id: string | undefined): boolean => {
    if (id === undefined) return false;
    const target = drafts.get(id);
    if (target !== undefined) return target.statement !== true;
    const route = parseNodeReference(reference);
    const slug =
      route?.kind === "spec" ? context.specSlug : route?.kind === "artifact" ? route.slug : "";
    return heldDocuments.has(slug);
  };
  for (const draft of drafts.values()) {
    if (draft.type !== "check" && draft.type !== "plan_task") continue;
    const cited = draft.pointers.serves ?? [];
    const named = cited.map(context.nodeIdOf);
    if (cited.some((reference, at) => namesNoStatement(reference, named[at]))) {
      draft.gaps = [...draft.gaps, "serves_not_requirement"];
    }
    if (
      draft.type === "check" &&
      draft.state !== undefined &&
      cited.length === 0 &&
      heldBlocks.has(draft.id)
    ) {
      draft.gaps = [...draft.gaps, "serves_nothing"];
    }
    if (
      draft.type === "plan_task" &&
      cited.length === 0 &&
      (draft.pointers.attempts ?? []).length === 0
    ) {
      draft.gaps = [...draft.gaps, "nobody_asked"];
    }
  }
}

/**
 * How an agent's decision stands with the reader, in the states the page draws
 * (`NODE_STATE_WORDS.decision`, R2): replaced by a later one first, since nothing waits on it
 * any longer; then a change the reader asked for, which waits on its agent and not on the
 * reader (`outline-core.ts`); then waiting for review; then kept, by the person whose name the
 * row draws after it (`TreeNode.keptBy`). A person's own decision is the answered ask, which
 * draws the ask's own state (`outline-core.ts`'s `addDecisions`).
 */
function decisionState(
  decision: Pick<DecisionEntry, "kept" | "replaced" | "waiting_review">,
  changed: boolean
): DecisionState | undefined {
  if (decision.replaced) return "replaced";
  if (changed) return "change_requested";
  if (decision.waiting_review) return "waiting_review";
  return decision.kept === null ? undefined : "kept";
}
