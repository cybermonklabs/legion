import type { IssueDecisions } from "../../api/types";
import { type DecisionDocuments, decisionBlockId } from "../decision-card/change-anchor";
import type { DocumentBlocks } from "./issue-tree";
import { type ChangeComment, type ChangedDecision, placeChangeComments } from "./review-rules";

/**
 * Where a Change of one of an issue's decisions is placed once the page has read the blocks of
 * the documents its decisions stand in: by the decision whose block holds the block its anchor
 * names (`decisionChangeComments`). The rules of the review list and of a Change are
 * `review-rules.ts`'s, which the header's count of what waits on the reader reads with no block;
 * this module adds the blocks alone, through the same `placeChangeComments`, so the tree
 * (`tree-drafts.ts`) and the Decisions filter (`decisions-filter/decisions-entries.ts`) place a
 * Change by one rule. It is pure and imports no code of the tree, only the type of a document's
 * blocks.
 *
 * What a decision's block holds is every block of its document whose markdown range lies inside
 * the decision's own (`ArtifactBlock.from`, `to`), the decision's block itself among them, in the
 * document's blocks (`DocumentBlocks`). The block an anchor was written in (`Anchor.block_id`) is
 * the lowest block holding the quote that carries an id (`pmdoc.BlockIDForRange`), so it names
 * the decision: the quote alone cannot, since two decisions can hold the same words.
 */

/**
 * Each change a person asked of a decision, by the comment's id, to the decision's own address
 * (`DecisionEntry.ref`), as `placeChangeComments` places it, on the words of the decision whose
 * block holds the anchor's block (`sectionsOf`). The decision is read from `documents`, the blocks
 * of the issue's documents the page has read. Only where the anchor stores no block, or that
 * document's blocks are not read or do not hold the anchor's block yet, does the quote alone
 * decide: the change is the first decision of that document whose words hold it.
 */
export function decisionChangeComments(
  decisions: Pick<IssueDecisions, "entries"> | undefined,
  comments: readonly ChangeComment[] | undefined,
  issue: DecisionDocuments,
  documents: readonly DocumentBlocks[] | undefined
): ReadonlyMap<string, string> {
  // The decision each block sits in, by document, read once for the first comment of each.
  const sections = new Map<string, ReadonlyMap<string, string | null>>();
  return placeChangeComments(decisions, comments, issue, (rows, artifactId, blockId) => {
    let placed = sections.get(artifactId);
    if (placed === undefined) {
      placed = sectionsOf(rows, documents?.find((one) => one.artifactId === artifactId)?.blocks);
      sections.set(artifactId, placed);
    }
    return placed.get(blockId);
  });
}

/**
 * The decision each block of one document sits in, by the block's id, to the decision's own
 * address: the decision whose own block (`decisionBlockId`) is that block or holds it - its
 * markdown range covers the block's - a replaced decision's included, and `null` for a block no
 * decision's block holds. Empty where the document's blocks are not read.
 */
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
