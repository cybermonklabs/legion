import type { Comment, DecisionEntry, IssueDecisions } from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import { isPersonDecision } from "../issue/decision-entries";
import { postDeletion } from "../refs/post-marks";
import { type DecisionDocuments, decisionDocumentId, decisionWords, flat } from "./change-anchor";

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

/**
 * Each change a person asked of a decision, by the comment's id, to the decision's own address
 * (`DecisionEntry.ref`): every comment a person wrote, anchored in the document a decision's block
 * stands in (`decisionDocumentId`) on its words, made after the decision last changed and after
 * it was last kept. A decision that was replaced takes no change. A quote is matched
 * against the decision's words as the server matches quotes (`pmdoc.FindQuote`), on its text and
 * not its markdown: the words of its own reading (`decisionWords`).
 *
 * The outline supplies `readSections` to identify a decision by the block holding the anchor.
 * An entry of null means the anchor belongs to no decision. When no block is known, the first
 * decision in the document whose words match the quote takes the change.
 */
export function decisionChangeComments(
  decisions: Pick<IssueDecisions, "entries"> | undefined,
  comments: readonly ChangeComment[] | undefined,
  issue: DecisionDocuments,
  readSections?: (
    artifactId: string,
    rows: readonly ChangedDecision[]
  ) => ReadonlyMap<string, string | null>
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
  // Read each document's sections once, and only for callers that have read its blocks.
  const sections =
    readSections === undefined ? undefined : new Map<string, ReadonlyMap<string, string | null>>();
  for (const comment of comments ?? []) {
    const anchor = comment.anchor;
    if (anchor === null || comment.author.kind !== "user") continue;
    const rows = byDocument.get(anchor.artifact_id);
    if (rows === undefined) continue;
    const quote = flat(anchor.quote);
    if (quote === "") continue;
    let section: string | null | undefined;
    if (sections !== undefined && readSections !== undefined && anchor.block_id) {
      let placed = sections.get(anchor.artifact_id);
      if (placed === undefined) {
        placed = readSections(anchor.artifact_id, rows);
        sections.set(anchor.artifact_id, placed);
      }
      section = placed.get(anchor.block_id);
    }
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
 * newest of the changes a person asked of it (`decisionChangeComments`, which `placed` holds where
 * the caller has read it already) that its author has not deleted. A deleted change keeps its
 * place under the decision (`decisionChangeComments` still holds it), but asks nothing any more: a
 * decision whose every change was deleted waits for review again, as it did before the first.
 * Each change is the comment as `comments` holds it, so a caller reads whatever else its read
 * gave of it.
 */
export function decisionChanges<Change extends ChangeComment>(
  decisions: Pick<IssueDecisions, "entries"> | undefined,
  comments: readonly Change[] | undefined,
  issue: DecisionDocuments,
  placed = decisionChangeComments(decisions, comments, issue)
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
