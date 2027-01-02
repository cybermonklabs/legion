import type { DecisionKeep, IssueDecisions } from "@legion/contracts";
import { api, type WriteBounds } from "../../api/client";
import { NothingSentError } from "../writes/keyed-write";
import { DECISION_ACT_WORDS } from "./decision-card-words";

export interface Keep {
  readonly blockId: string;
  readonly documentId: string;
  readonly issueKey: string;
  readonly textSha256: string;
}

/**
 * The address names the issue and the block, not the document, and the server takes the oldest document that holds
 * the block. A copied document keeps its block ids, so two documents of one issue can hold the same one.
 */
export async function sendKeep(
  { entries }: IssueDecisions,
  { blockId, documentId, issueKey, textSha256 }: Keep,
  bounds: WriteBounds
): Promise<DecisionKeep> {
  const shared = entries?.some(
    ({ document, node, replaced }) =>
      node.kind === "block" &&
      !replaced &&
      document?.block_id === blockId &&
      document.artifact_id !== documentId
  );
  if (shared) throw new NothingSentError(DECISION_ACT_WORDS.keep_same_id);
  return api.keepDecision(issueKey, blockId, textSha256, bounds);
}
