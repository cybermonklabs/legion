import type { Comment, DecisionEntry, IssueDecisions } from "@legion/contracts";
import { compareTimestamps } from "../../lib/timestamps";
import {
  type DecisionDocuments,
  decisionDocumentId,
  decisionWords,
  flat,
} from "../decision-card/change-anchor";
import { isPersonDecision } from "../issue/decision-entries";
import { postDeletion } from "../refs/post-marks";

export type ChangeComment = Pick<
  Comment,
  "anchor" | "author" | "body" | "created_at" | "deleted_at" | "edited_at" | "id"
>;

type ChangedDecision = Pick<
  DecisionEntry,
  "changed_at" | "document" | "kept" | "node" | "ref" | "replaced" | "text" | "text_tree"
>;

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

export function changeDocumentIds(
  issue: DecisionDocuments,
  decisions: Pick<IssueDecisions, "entries"> | undefined
): ReadonlySet<string> {
  return new Set(changeableByDocument(issue, decisions).keys());
}

export function decisionChangeComments(
  decisions: Pick<IssueDecisions, "entries"> | undefined,
  comments: readonly ChangeComment[] | undefined,
  issue: DecisionDocuments
): ReadonlyMap<string, string> {
  const changes = new Map<string, string>();
  const byDocument = changeableByDocument(issue, decisions);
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
    const row = rows.find((one) => holds(one, quote));
    if (row !== undefined && after(comment.created_at, row)) changes.set(comment.id, row.ref);
  }
  return changes;
}

export function decisionChanges<Change extends ChangeComment>(
  decisions: Pick<IssueDecisions, "entries"> | undefined,
  comments: readonly Change[] | undefined,
  issue: DecisionDocuments
): ReadonlyMap<string, Change> {
  const placed = decisionChangeComments(decisions, comments, issue);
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

function after(at: string, row: ChangedDecision): boolean {
  const since = [row.changed_at, row.kept?.kept_at].filter(
    (moment): moment is string => typeof moment === "string"
  );
  return since.every((moment) => compareTimestamps(at, moment) > 0);
}
