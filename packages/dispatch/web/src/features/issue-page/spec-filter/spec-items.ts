import type { Actor } from "../../../api/types";
import { namedNodeLine } from "../outline/conversation-model";
import { lifeVisibilityMarks, type OutlineKind, outlineKind } from "../outline/node-kind-tables";
import {
  type NeutralKindMark,
  type NodeMark,
  neutralKindMark,
  resolveNodeMarks,
} from "../outline/node-marks";
import type {
  OutlineNode,
  OutlineReadFailure,
  OutlineSource,
  OutlineTuple,
} from "../outline/outline-source";
import { STATE_LINES } from "../page-words";
import { deciderOf } from "../tree-drafts";
import type { FailedRead } from "../tree-read-state";
import { firstSentenceOf, type SpecKind, type SpecMaker } from "./spec-decided-by";

/**
 * Spec's items over the one canonical tree read (Task 2's `projectOutline`): each requirement and
 * each criterion of the issue as one item, in the read's order, with the decisions whose `shaped`
 * tie names it (R4, R15.3-4, R19.1, R19.11).
 *
 * - **Requirements and criteria together.** Spec draws a criterion with the statements and counts
 *   it with them (R15.3), and keeps it distinct from a requirement (R15.4): each item carries its
 *   kind's neutral mark, the word and the shape Task 3's kind table gives it (`neutralKindMark`),
 *   never a colour. Each item is the stored node itself, so its identity is Verification's (R4.2).
 * - **The decisions that shaped it.** Each decision node, or answered question, whose `shaped`
 *   tuple names the item. A decision that restates a person's answer has no Spec line (R19.4).
 *   An agent's replaced decision is no longer a decision the item stands on, and draws no line;
 *   a person's decision always stands, and carries only "Replaced" where that holds (R19.11).
 * - **A person's before an agent's.** Who decided is the `decided_by` tuple's far end, else the
 *   person who answered the question or the author the read holds for a decision block; a
 *   person's decisions stand before an agent's, each group in the read's order (R19.11).
 * - **Nothing made up.** An item no tie names has no decision; a tie whose decision the read
 *   holds no node for is unresolved, and is neither drawn as a decision nor as none (R4.4).
 * - **Marks from the read alone.** Each item and each decision carries the life and visibility
 *   marks the read's `state` and `visibility` give it (`resolveNodeMarks`), never a raw token.
 */

/** One decision that shaped an item, as Spec's column and the item's line name it. */
export interface SpecItemDecision {
  /** The decision's own node, or the answered question that holds a person's answer. */
  readonly nodeId: string;
  readonly kind: Extract<OutlineKind, "ask" | "decision">;
  readonly maker: SpecMaker;
  /** Who decided, from the read; absent where it names nobody ("Author unknown", R19.2). */
  readonly by: Actor | undefined;
  /** The decision's first line: an agent's or a person's decision block's first line, or the
   *  first sentence of a person's answer, or the options they chose where they wrote none. */
  readonly line: string;
  /** A person's replaced decision, whose one state word is "Replaced" (R19.11). */
  readonly replaced: boolean;
  readonly marks: readonly NodeMark[];
}

/** One requirement or criterion of the issue, as Spec draws it. */
export interface SpecItem {
  readonly nodeId: string;
  readonly node: OutlineNode;
  readonly kind: SpecKind;
  readonly kindMark: NeutralKindMark;
  readonly marks: readonly NodeMark[];
  /** The decisions that shaped it, a person's before an agent's (R19.11). */
  readonly decisions: readonly SpecItemDecision[];
  /** The decisions a tie names that the read holds no node for: the item's provenance is not
   *  known whole, so it is not drawn as shaped by none (content map S03). */
  readonly unresolved: readonly string[];
}

export interface SpecItemsModel {
  readonly items: readonly SpecItem[];
  /** What Spec counts: its requirements and its criteria, and the two together (R15.3). */
  readonly counts: {
    readonly criteria: number;
    readonly requirements: number;
    readonly total: number;
  };
}

/** The Spec kind of `node`, or undefined for a node Spec draws as no item. */
export function specKindOf(node: Pick<OutlineNode, "kind" | "supertag">): SpecKind | undefined {
  const kind = outlineKind(node);
  return kind === "requirement" || kind === "criterion" ? kind : undefined;
}

/** Spec's items over `source`, in the read's order. */
export function projectSpecItems(source: OutlineSource): SpecItemsModel {
  const issue = source.pages[0]?.issue;
  const shaping = new Map<string, OutlineTuple[]>();
  const deciders = new Map<string, OutlineTuple>();
  for (const tuple of source.tuples) {
    if (tuple.kind === "decided_by") deciders.set(tuple.from.id, tuple);
    if (tuple.kind !== "shaped") continue;
    const held = shaping.get(tuple.to.id);
    if (held === undefined) shaping.set(tuple.to.id, [tuple]);
    else held.push(tuple);
  }
  const items: SpecItem[] = [];
  for (const node of source.nodes.values()) {
    const kind = specKindOf(node);
    if (kind === undefined || source.noRowNodes.has(node.id)) continue;
    // A node of another issue is that issue's statement, which its own Spec draws.
    if ((node.issue ?? issue) !== issue) continue;
    const decisions: SpecItemDecision[] = [];
    const unresolved: string[] = [];
    for (const tie of shaping.get(node.id) ?? []) {
      if (source.restated.has(tie.from.id)) continue;
      const decision = source.nodes.get(tie.from.id);
      if (decision === undefined) {
        unresolved.push(tie.from.id);
        continue;
      }
      const drawn = decisionOf(decision, source, deciders);
      if (drawn !== undefined && !decisions.some((one) => one.nodeId === drawn.nodeId)) {
        decisions.push(drawn);
      }
    }
    items.push({
      decisions: [
        ...decisions.filter((one) => one.maker === "person"),
        ...decisions.filter((one) => one.maker === "agent"),
      ],
      kind,
      kindMark: neutralKindMark(kind),
      marks: marksOf(node, kind),
      node,
      nodeId: node.id,
      unresolved,
    });
  }
  const criteria = items.filter((item) => item.kind === "criterion").length;
  return {
    counts: { criteria, requirements: items.length - criteria, total: items.length },
    items,
  };
}

/**
 * The one line a failed read of Spec draws: "Could not load the statements.", whatever the read
 * answered, with that read's own Retry, and no second line for its decisions (R19.25).
 */
export function specFailedRead(failure: OutlineReadFailure | undefined): FailedRead | undefined {
  if (failure === undefined) return undefined;
  return { ...failure, message: STATE_LINES.statements_unreadable };
}

/** The marks the read gives `node`, those its kind carries (`lifeVisibilityMarks`). */
function marksOf(node: OutlineNode, kind: OutlineKind): readonly NodeMark[] {
  const allowed: readonly string[] = lifeVisibilityMarks[kind];
  const marks = resolveNodeMarks(node.state, node.visibility);
  return marks.filter((mark) => allowed.includes(mark.word));
}

/** `node` as a decision that shaped an item: a decision node, or a question a person answered.
 *  Undefined for an open or declined question, which decided nothing, for an agent's replaced
 *  decision, and for a node of any other kind. A question's answer is a person's unless its
 *  `decided_by` names an agent. */
function decisionOf(
  node: OutlineNode,
  source: OutlineSource,
  deciders: ReadonlyMap<string, OutlineTuple>
): SpecItemDecision | undefined {
  const kind = outlineKind(node);
  if (kind !== "decision" && kind !== "ask") return undefined;
  const answer = kind === "ask" ? answerOf(node) : undefined;
  if (kind === "ask" && answer === undefined) return undefined;
  const by = deciderOfNode(node, source, deciders, answer?.by);
  const maker: SpecMaker =
    by?.kind === "user" || (kind === "ask" && by === undefined) ? "person" : "agent";
  const replaced = node.attributes.replaced === true || node.attributes.replaced === "true";
  if (replaced && maker === "agent") return undefined;
  return {
    by,
    kind,
    line: answer?.line ?? namedNodeLine(node),
    maker,
    marks: marksOf(node, kind),
    nodeId: node.id,
    replaced,
  };
}

/** A person's answer to the question `node`, where the read holds one: who answered, and its
 *  first sentence, or the options they chose where they wrote no words. */
function answerOf(node: OutlineNode): { by: string | undefined; line: string } | undefined {
  const ask = node.ask;
  if (ask === null || typeof ask !== "object") return undefined;
  const fields = ask as Readonly<Record<string, unknown>>;
  if (fields.answer_state !== "answered") return undefined;
  const words = typeof fields.answer === "string" ? firstSentenceOf(fields.answer) : "";
  const selected = Array.isArray(fields.selected)
    ? fields.selected.filter((label): label is string => typeof label === "string")
    : [];
  return {
    by: typeof fields.answered_by === "string" ? fields.answered_by : undefined,
    line: words === "" ? selected.join(", ") : words,
  };
}

/** Who decided `node`: the far end of its `decided_by` tuple, a session named by the title the
 *  read gives its node; where the read holds no such tuple (Spec's read sends none), a
 *  question's answerer, or the author the read holds for a decision block. A question's author
 *  asked it and decided nothing, so it is never read as the decider. Nobody where the read names
 *  none, which is the one place "Author unknown" stands (R19.2). */
function deciderOfNode(
  node: OutlineNode,
  source: OutlineSource,
  deciders: ReadonlyMap<string, OutlineTuple>,
  answeredBy: string | undefined
): Actor | undefined {
  const tuple = deciders.get(node.id);
  if (tuple !== undefined) {
    const decider = source.nodes.get(tuple.to.id);
    return actorOf(tuple.to.kind, tuple.to.id, sessionTitle(decider?.author[0]));
  }
  if (outlineKind(node) === "ask") {
    return answeredBy === undefined ? undefined : actorOf("person", answeredBy, undefined);
  }
  const author = node.author[0];
  return author === undefined ? undefined : actorOf(author.kind, author.id, sessionTitle(author));
}

/** An author the read names, by the kind of its node or record and its id, as the page names an
 *  author (`deciderOf`): a person by login, a session with the title it stamped. */
function actorOf(kind: unknown, id: unknown, title: string | undefined): Actor | undefined {
  if (typeof id !== "string") return undefined;
  const named = title === undefined ? {} : { title };
  if (kind === "person" || kind === "user") return deciderOf({ id, kind: "person" });
  return kind === "session" ? deciderOf({ id, kind: "session", ...named }) : undefined;
}

/** The title a session's author record carries as its origin. */
function sessionTitle(author: Readonly<Record<string, unknown>> | undefined): string | undefined {
  const origin = author?.origin;
  if (origin === null || typeof origin !== "object") return undefined;
  const title = (origin as Readonly<Record<string, unknown>>).session_title;
  return typeof title === "string" ? title : undefined;
}
