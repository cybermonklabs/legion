import type { DecisionEntry } from "@legion/contracts";
import { useQueryClient } from "@tanstack/react-query";
import { useMemo } from "react";
import { invalidateWaitingForPaused } from "../../api/query-client";
import { useReadBound } from "../../api/read-bound";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { issueDecisionsQuery } from "../doc/spec-marks";
import { wordsOf } from "../refs/tree-fragment";
import { endedWithoutVerdict } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import {
  anchorBlock,
  applyDecisionKeep,
  changeSubject,
  changeWordsOf,
  changeWrite,
  decisionBlockId,
} from "./change-anchor";
import type { CardChangeAct, CardKeepAct } from "./DecisionCard";
import { DECISION_ACT_WORDS } from "./decision-card-words";
import { sendKeep } from "./keep-send";
import { useChangeSend } from "./useChangeSend";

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
  const anchor = useMemo(() => {
    const tree = anchorBlock(decision);
    return tree === undefined ? undefined : { quote: wordsOf(tree), tree };
  }, [decision]);
  const quote = anchor?.quote;
  const blockId = decisionBlockId(decision);
  const keep = useKeyedWrite({
    inline: true,
    issue: issueKey,
    label: () => `${DECISION_ACT_WORDS.keep} ${name}`,
    method: "PUT",
    write: async (block: string, bounds) =>
      sendKeep(
        await queryClient.ensureQueryData(issueDecisionsQuery(issueKey, true)),
        { blockId: block, documentId, issueKey, textSha256: decision.text_sha256 },
        bounds
      ),
    onMutate: pressOfWrite,
    onSuccess: (kept, _input, press: WritePress) => {
      if (kept === null) {
        return holdThroughRead(invalidateWaitingForPaused(queryClient, decisionsKey), press);
      }
      applyDecisionKeep(queryClient, decisionsKey, kept, decision);
    },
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
      anchor === undefined || sendChange === undefined
        ? undefined
        : {
            change: sendChange,
            error: send.error,
            kept: kept === undefined ? undefined : { ...kept, body: changeWordsOf(kept.body) },
            pending: reading || send.isPending || send.keptPending,
            quote: anchor.quote,
            quoteTree: anchor.tree,
          },
    keep:
      blockId === undefined
        ? undefined
        : {
            error: keep.error,
            keep: () => keep.mutate(blockId),
            pending: keep.isPending,
          },
  };
}
