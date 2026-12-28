import type { IssueDecisions } from "../../api/types";
import { type DecisionDocuments, decisionBlockId } from "../decision-card/change-anchor";
import {
  type ChangeComment,
  type ChangedDecision,
  decisionChangeComments as commentsByQuote,
  decisionChanges as newestChanges,
} from "../decision-card/decision-changes";
import type { DocumentBlocks } from "./issue-tree";

export function decisionChangeComments(
  decisions: Pick<IssueDecisions, "entries"> | undefined,
  comments: readonly ChangeComment[] | undefined,
  issue: DecisionDocuments,
  documents: readonly DocumentBlocks[] | undefined
): ReadonlyMap<string, string> {
  if (documents === undefined) return commentsByQuote(decisions, comments, issue);
  const sections = new Map<string, ReadonlyMap<string, string | null>>();
  return commentsByQuote(decisions, comments, issue, (anchor, rows, matchesQuote) => {
    if (!anchor.block_id) return rows.find(matchesQuote);
    let placed = sections.get(anchor.artifact_id);
    if (placed === undefined) {
      placed = sectionsOf(
        rows,
        documents.find((one) => one.artifactId === anchor.artifact_id)?.blocks
      );
      sections.set(anchor.artifact_id, placed);
    }
    const section = placed.get(anchor.block_id);
    return section === undefined
      ? rows.find(matchesQuote)
      : rows.find((row) => row.ref === section && matchesQuote(row));
  });
}

export function decisionChanges<Change extends ChangeComment>(
  decisions: Pick<IssueDecisions, "entries"> | undefined,
  comments: readonly Change[] | undefined,
  issue: DecisionDocuments,
  documents: readonly DocumentBlocks[] | undefined,
  placed = decisionChangeComments(decisions, comments, issue, documents)
): ReadonlyMap<string, Change> {
  return newestChanges(decisions, comments, issue, placed);
}

function sectionsOf(
  decisions: readonly ChangedDecision[],
  blocks: DocumentBlocks["blocks"] | undefined
): ReadonlyMap<string, string | null> {
  const own = new Map(
    decisions.flatMap((row) => {
      const block = decisionBlockId(row);
      return block === undefined ? [] : [[block, row.ref] as const];
    })
  );
  const spans = (blocks ?? []).flatMap((block) => {
    const ref = own.get(block.id);
    return ref === undefined ? [] : [{ from: block.from, ref, to: block.to }];
  });
  const sections = new Map<string, string | null>();
  for (const block of blocks ?? []) {
    const holder = spans.find((span) => span.from <= block.from && block.to <= span.to);
    sections.set(block.id, holder?.ref ?? null);
  }
  return sections;
}
