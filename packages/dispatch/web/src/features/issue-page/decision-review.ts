import type { Comment, IssueDecisions } from "../../api/types";
import type { DecisionDocuments } from "../decision-card/change-anchor";
import { changeableByDocument } from "./outline-core";

/** The mounted document-query adapter for Changes; classification lives in `outline-core.ts`. */

/** The fields of a comment this module reads, and when its author last edited it, which the
 *  Decisions view draws a Change with (`decisions-parts.ts`'s `DecisionChange`). */
export type ChangeComment = Pick<
  Comment,
  "anchor" | "author" | "body" | "created_at" | "deleted_at" | "edited_at" | "id"
>;

/**
 * The documents a Change of one of the issue's decisions can be anchored in
 * (`changeableByDocument`). A caller reads the blocks of those of them the tree reads, which name
 * the decision whose block holds a Change's anchor (`decisionChangeComments`): the Decisions
 * filter reads them so, and the tree reads them all. Dashboard's list reads the comments of each
 * (`dashboard/useWaitingItems.ts`).
 */
export function changeDocumentIds(
  issue: DecisionDocuments,
  decisions: Pick<IssueDecisions, "entries"> | undefined
): ReadonlySet<string> {
  return new Set(changeableByDocument(issue, decisions).keys());
}
