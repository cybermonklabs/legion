import type { Comment, DecisionEntry, IssueDecisions } from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import {
  type DecisionDocuments,
  decisionDocumentId,
  decisionWords,
  flat,
} from "../decision-card/change-anchor";
import { isPersonDecision } from "../issue/decision-entries";
import { postDeletion } from "../refs/post-marks";

/**
 * Which of an issue's decisions wait for the reader's review, and which a reader asked to
 * change: the pure rules of both that the header's count of what waits on the reader reads
 * (`dashboard/useWaitingItems.ts`'s `waitingItems`), on today's pages and on the new one.
 *
 * They hold no React, make no request, and import nothing of the tree's model - `tree-drafts.ts`,
 * `issue-tree.ts`, `useIssueTree.ts` - not even its types, so a chunk of today's pages and the
 * Dashboard chunk hold the rules the tree reads without the tree (`web/scripts/today-chunks.ts`,
 * rules 1 and 2). The tree (`tree-drafts.ts`) and the Decisions filter
 * (`decisions-filter/decisions-parts.ts`) read the same rules, so given the same reads they
 * agree. The count reads no block of the documents the decisions stand in, so it places a Change
 * by its quote, the first decision of that document whose words hold it (`placeChangeComments`).
 * Where the page reads those blocks, `decision-review.ts` places a Change by the decision whose
 * block holds the block its anchor names, through the same rule: the two then differ, as
 * `waiting.test.ts` pins.
 *
 * An agent's decision is a `decision` block of one of the issue's documents, the spec's or
 * another's (`decisionread`): the decisions read's entry for it (`DecisionEntry`) names it by that
 * block's address (`DecisionEntry.ref`) and answers its text as that one block, whose own content
 * is what the decision says (`decisionContent`). A person's decision is the answered ask itself,
 * whose address is the ask's, or a `decision` block whose `decided_by` names a person
 * (`isPersonDecision`): no Change is written on it, and it is on no review list.
 *
 * A Change is a comment of the issue anchored to the decision's own words in the document its
 * block stands in (`DecisionActions.tsx`, and the decision card's `useDecisionWrites.ts`);
 * `changeAnchor` gives the quote and the occurrence it is written with, counted over that
 * document's own reading, so it lands on the decision's first block that is no heading though
 * another decision, or the document's text around it, holds the same words. The decisions read
 * holds no state for it. So the page reads it from the comments it already reads: every comment
 * a person anchored inside a decision's block, on that decision's words, since that decision
 * last changed is a change they asked for, and is drawn under it (`placeChangeComments`); the
 * newest is the change the decision waits on (`decisionChanges`). The decision then waits on its
 * agent, not on the reader: it says it was changed, and it leaves the review list and every count
 * of what waits on the reader. Once the agent edits the decision, every change is older than its
 * words and the decision waits for review again. A change its author deleted is no longer asked
 * for: it stays drawn under the decision, as the deleted line (`tree-drafts.ts`'s `addTurns`), but
 * no decision waits on it (`decisionChanges`), so a decision whose every change was deleted waits
 * for review again.
 */

/** The fields of a comment this module reads, and when its author last edited it, which the
 *  Decisions view draws a Change with (`decisions-parts.ts`'s `DecisionChange`). */
export type ChangeComment = Pick<
  Comment,
  "anchor" | "author" | "body" | "created_at" | "deleted_at" | "edited_at" | "id"
>;

/** The fields of a decision this module reads: an entry of the decisions read. */
export type ChangedDecision = Pick<
  DecisionEntry,
  "changed_at" | "document" | "kept" | "node" | "ref" | "replaced" | "text" | "text_tree"
>;

/**
 * Whether `decision` is an entry of the review list (R35): an agent's decision that waits for a
 * person's review - neither kept as it reads now nor replaced, which is the server's
 * `waiting_review` - that a link ties to a statement of this issue, and that the reader has not
 * asked to change since it last changed (`changed`).
 * `isCoverageStatement` answers whether an address names a statement as the list reads one, a
 * requirement the coverage read holds: a caller passes `coverageStatements(issue, coverage)`
 * (`statement-rules.ts`), not the rows' `isStatement` (`issue-tree.ts`).
 *
 * It is the one rule that decides the list, so the count of what waits on the reader (R13), the
 * filter's "to review" signal and the node's own `waiting` read it too and cannot disagree with
 * the list.
 */
export function inReviewList(
  decision: Pick<DecisionEntry, "shaped" | "waiting_review">,
  isCoverageStatement: (reference: string) => boolean,
  changed = false
): boolean {
  return (
    !changed &&
    decision.waiting_review &&
    (decision.shaped ?? []).some(
      (link) => link.to.ref !== undefined && isCoverageStatement(link.to.ref)
    )
  );
}

/**
 * Each of the issue's decisions a Change can be asked of, by the document its block stands in
 * (`decisionDocumentId`), replaced ones included: their blocks hold blocks too, and a comment
 * anchored in one changes no other decision. Those are the decisions an agent made: an agent's
 * `decision` block and an agent's section of the release before. A person's decision
 * (`isPersonDecision`) is none - an answered ask, though the read names the document its block
 * stands in, a `decision` block whose `decided_by` names a person, and a section of the release
 * before that cites an ask - since what a person decided is theirs and every view places it as
 * its decider's, and no Change is written on it. Nor is an ask that is open or declined, which
 * decided nothing.
 */
function changeableByDocument(
  issue: DecisionDocuments,
  decisions: Pick<IssueDecisions, "entries"> | undefined
): ReadonlyMap<string, readonly ChangedDecision[]> {
  const byDocument = new Map<string, ChangedDecision[]>();
  for (const row of decisions?.entries ?? []) {
    const document =
      row.node.kind === "ask" || isPersonDecision(row) ? undefined : decisionDocumentId(issue, row);
    if (document === undefined) continue;
    const held = byDocument.get(document);
    if (held === undefined) byDocument.set(document, [row]);
    else held.push(row);
  }
  return byDocument;
}

/**
 * The documents a Change of one of the issue's decisions can be anchored in
 * (`changeableByDocument`). A caller reads the blocks of those of them the tree reads, which name
 * the decision whose block holds a Change's anchor (`decision-review.ts`'s
 * `decisionChangeComments`): the Decisions filter reads them so, and the tree reads them all.
 * Dashboard's list reads the comments of each (`dashboard/useWaitingItems.ts`).
 */
export function changeDocumentIds(
  issue: DecisionDocuments,
  decisions: Pick<IssueDecisions, "entries"> | undefined
): ReadonlySet<string> {
  return new Set(changeableByDocument(issue, decisions).keys());
}

/** Which decision holds the block `blockId` of the document `artifactId`, among `decisions`, that
 *  document's decisions a Change can be asked of: the decision's own address, `null` for a block
 *  no decision's block holds, or `undefined` where the caller cannot say, which leaves the quote
 *  alone to decide (`placeChangeComments`). */
export type ChangeSection = (
  decisions: readonly ChangedDecision[],
  artifactId: string,
  blockId: string
) => string | null | undefined;

/**
 * Each change a person asked of a decision, by the comment's id, to the decision's own address
 * (`DecisionEntry.ref`): every comment a person wrote, anchored in the document a decision's block
 * stands in (`decisionDocumentId`) on the words of the decision that holds it, made after the
 * decision last changed and after it was last kept. A decision that was replaced takes no change:
 * nothing waits on it any longer. A quote is matched against the decision's words as the server
 * matches quotes (`pmdoc.FindQuote`), on its text and not its markdown: the words of its own
 * reading (`decisionWords`).
 *
 * The decision that holds a comment is the one `sectionOf` names for the block the anchor stores
 * (`decision-review.ts`'s `decisionChangeComments` names it from the document's blocks). Where
 * the anchor stores no block, or no `sectionOf` is given or it cannot say, the quote alone
 * decides: the change is the first decision of that document whose words hold it. A block no
 * decision's block holds belongs to no decision, and a comment anchored there is no change. Every
 * comment it holds is drawn under its decision; one older than the decision's words is no change
 * and is not held.
 */
export function placeChangeComments(
  decisions: Pick<IssueDecisions, "entries"> | undefined,
  comments: readonly ChangeComment[] | undefined,
  issue: DecisionDocuments,
  sectionOf?: ChangeSection
): ReadonlyMap<string, string> {
  const changes = new Map<string, string>();
  const byDocument = changeableByDocument(issue, decisions);
  // A decision's whole words as a quote is matched against them (`decisionWords`), for each one a
  // change can be asked of.
  const words = new Map(
    [...byDocument.values()]
      .flat()
      .filter((row) => !row.replaced)
      .map((row) => [row.ref, flat(decisionWords(row))])
  );
  if (words.size === 0) return changes;
  const holds = (row: ChangedDecision, quote: string): boolean =>
    words.get(row.ref)?.includes(quote) === true;
  for (const comment of comments ?? []) {
    const anchor = comment.anchor;
    if (anchor === null || comment.author.kind !== "user") continue;
    const rows = byDocument.get(anchor.artifact_id);
    if (rows === undefined) continue;
    const quote = flat(anchor.quote);
    if (quote === "") continue;
    const section = anchor.block_id
      ? sectionOf?.(rows, anchor.artifact_id, anchor.block_id)
      : undefined;
    const row =
      section === undefined
        ? rows.find((one) => holds(one, quote))
        : rows.find((one) => one.ref === section && holds(one, quote));
    if (row !== undefined && after(comment.created_at, row)) changes.set(comment.id, row.ref);
  }
  return changes;
}

/**
 * The change each decision waits on, by the decision's own address (`DecisionEntry.ref`): the
 * newest of the changes a person asked of it that its author has not deleted, among `placed`, the
 * changes placed by their decisions. A caller that has read no block places them by their quotes,
 * which is what it gets where it hands no `placed` (`placeChangeComments`), as the header's count
 * does; the tree and the Decisions filter hand the placing by blocks (`decision-review.ts`'s
 * `decisionChangeComments`). A deleted change keeps its place under the decision (`placed` still
 * holds it), but asks nothing any more: a decision whose every change was deleted waits for
 * review again, as it did before the first. A decision with none is not held. Each change is the
 * comment as `comments` holds it, so a caller reads whatever else its read gave of it.
 */
export function decisionChanges<Change extends ChangeComment>(
  decisions: Pick<IssueDecisions, "entries"> | undefined,
  comments: readonly Change[] | undefined,
  issue: DecisionDocuments,
  placed: ReadonlyMap<string, string> = placeChangeComments(decisions, comments, issue)
): ReadonlyMap<string, Change> {
  const changes = new Map<string, Change>();
  for (const comment of comments ?? []) {
    const ref = placed.get(comment.id);
    if (ref === undefined || postDeletion(comment) !== null) continue;
    const held = changes.get(ref);
    if (held === undefined || compareTimestamps(comment.created_at, held.created_at) > 0) {
      changes.set(ref, comment);
    }
  }
  return changes;
}

/** Whether a comment made at `at` is newer than the decision's words and its last Keep. */
function after(at: string, row: ChangedDecision): boolean {
  const since = [row.changed_at, row.kept?.kept_at].filter(
    (moment): moment is string => typeof moment === "string"
  );
  return since.every((moment) => compareTimestamps(at, moment) > 0);
}
