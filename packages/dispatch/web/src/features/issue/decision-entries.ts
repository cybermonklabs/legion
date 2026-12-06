import type { DecisionEntry } from "../../api/types";

/**
 * The entries of the Decisions read (`GET /api/v2/issues/{key}/decisions`), which every view of
 * an issue's decisions reads: the Decisions tab, the issue page's tree, its Decisions filter and
 * its count of what waits, a decision's Keep and Change, the margin's decision cards and the
 * spec's stale marks. Each reads `entries` and nothing else of the read, so the page holds that
 * read under its one query key (`spec-marks.ts`'s `issueDecisionsQuery`) as the server answers
 * it.
 *
 * This module is pure: it holds no React and makes no request.
 */

/** Whether an entry of the Decisions read is a decision: a `decision` block, whoever decided it,
 *  or an ask a person answered. An open ask is a question, and a declined one decided nothing, so
 *  neither is a decision a view draws beside the nodes its `shaped` tuples reach, as the old
 *  `decisions` member never held them. */
export function isDecisionEntry(entry: Pick<DecisionEntry, "answer_state" | "kind">): boolean {
  return entry.kind === "agent" || entry.answer_state === "answered";
}

/** Whether a person made the decision `entry` is: an ask they answered (an entry of kind
 *  `person`), or a `decision` block whose `decided_by` names a person, since a block's `kind` is
 *  the node's shape, `agent` whoever decided it. */
export function isPersonDecision(entry: Pick<DecisionEntry, "decided_by" | "kind">): boolean {
  return entry.kind === "person" || entry.decided_by?.kind === "person";
}

/**
 * The ask a person's decision is, by the ask's id: an answered ask's entry names it as its own
 * node. Undefined for an agent's decision, whose block is its own node. Every view that draws a
 * person's decision at its ask - the tree's node and its `shaped` edge, the Decisions filter's
 * entry - reads the ask here, so they cannot disagree.
 */
export function personDecisionAsk(
  entry: Pick<DecisionEntry, "from_ask" | "kind" | "node">
): string | undefined {
  if (entry.kind !== "person") return undefined;
  if (entry.node.kind === "ask") return entry.node.id;
  // A section of the decisions document an earlier release stored that cites an ask is a
  // person's decision too, whose node and address are its heading block's, which names no ask: it
  // is the decision of the first ask it cites (`from_ask`), the one that release drew it under
  // first.
  // kept for one release: compat-objects
  return entry.from_ask?.[0];
}
