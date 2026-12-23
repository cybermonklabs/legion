import { useQueryClient } from "@tanstack/react-query";
import { useMemo } from "react";

import { api } from "../../api/client";
import { invalidateWaitingForPaused } from "../../api/query-client";
import { useReadBound } from "../../api/read-bound";
import type { DecisionEntry } from "../../api/types";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { issueDecisionsQuery } from "../doc/spec-marks";
import { endedWithoutVerdict } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import {
  anchorQuote,
  applyDecisionKeep,
  changeSubject,
  changeWordsOf,
  changeWrite,
  decisionBlockId,
} from "./change-anchor";
import type { CardChangeAct, CardKeepAct } from "./DecisionCard";
import { DECISION_ACT_WORDS } from "./decision-card-words";
import { useChangeSend } from "./useChangeSend";

/**
 * Keep and Change on a decision of the decisions read's entries (`issueDecisionsQuery`), as the
 * card's caller hands them to it: the writes the Decisions tab makes, which its comments margin
 * and Dashboard make too (R19, R21).
 *
 * Keep is `POST /api/v1/artifacts/{id}/blocks/{block_id}/keep` on the decision's own block
 * (`decisionBlockId`) of the document it stands in, with the sum of the text the card showed, so
 * a decision the agent changed since is refused (`409 DECISION_CHANGED`) rather than agreed with.
 * An answered Keep is stored by `applyDecisionKeep`, so every card that reads the decisions from
 * that key settles with it, two copies of one decision among them. A Keep that landed with no
 * answer, or that ended leaving open whether it was made, reads the decisions again, and Keep
 * stays held through that read, one the network paused included (`invalidateWaitingForPaused`),
 * so it cannot be pressed again while the decision still shows waiting.
 *
 * Change is a comment of the issue anchored to the decision's words in the document its block
 * stands in (`changeCommentInput`), sent as `DecisionActions.tsx` sends it (`useChangeSend`, which
 * says how the send reads its anchor and how a Send that stands for a kept Change goes).
 * `undefined` for a decision whose headings are all it holds, which has no words to anchor on. It
 * is made from its request alone, so the store keeps it from the press, and it is the
 * decision's (`change:<decision address>`): a card drawn for the decision after a reload takes
 * up a Change the reload ended without Dispatch's verdict (`CardChangeAct.kept`).
 */
export function useDecisionWrites({
  decision,
  documentId,
  issueKey,
  name,
}: {
  decision: DecisionEntry;
  documentId: string;
  issueKey: string;
  name: string;
}): { change: CardChangeAct | undefined; keep: CardKeepAct | undefined } {
  const queryClient = useQueryClient();
  const decisionsKey = issueDecisionsQuery(issueKey, true).queryKey;
  const [, holdThroughRead] = useReadBound(decisionsKey);
  const quote = useMemo(() => anchorQuote(decision), [decision]);
  const blockId = decisionBlockId(decision);
  const keep = useKeyedWrite({
    inline: true,
    issue: issueKey,
    label: () => `${DECISION_ACT_WORDS.keep} ${name}`,
    method: "POST",
    write: (input: { block: string; document: string }, bounds) =>
      api.keepDecision(input.document, input.block, decision.text_sha256, bounds),
    onMutate: pressOfWrite,
    onSuccess: (kept, _input, press: WritePress) => {
      // Not `applyDecisionKeep` for a Keep that landed with no answer (`null`): it drops the
      // re-read's promise, which the hold needs.
      if (kept === null) {
        return holdThroughRead(invalidateWaitingForPaused(queryClient, decisionsKey), press);
      }
      applyDecisionKeep(queryClient, decisionsKey, kept, decision);
    },
    // A Keep that may have been made is drawn by the same read as one that landed with no answer.
    onError: (error, _input, press) =>
      endedWithoutVerdict(error)
        ? holdThroughRead(invalidateWaitingForPaused(queryClient, decisionsKey), press ?? null)
        : undefined,
  });
  const send = useKeyedWrite({
    drawnFor:
      decision.waiting_review && !decision.replaced && quote !== undefined
        ? changeSubject(decision.ref)
        : undefined,
    inline: true,
    label: () => `${DECISION_ACT_WORDS.change_to} ${name}`,
    ...changeWrite(issueKey, documentId, decision.ref),
  });
  const { reading, sendChange } = useChangeSend({ decision, documentId, queryClient, quote, send });
  const { kept } = send;
  return {
    change:
      quote === undefined || sendChange === undefined
        ? undefined
        : {
            change: sendChange,
            error: send.error,
            kept: kept === undefined ? undefined : { ...kept, body: changeWordsOf(kept.body) },
            pending: reading || send.isPending || send.keptPending,
            quote,
          },
    keep:
      blockId === undefined
        ? undefined
        : {
            error: keep.error,
            keep: () => keep.mutate({ block: blockId, document: documentId }),
            pending: keep.isPending,
          },
  };
}
