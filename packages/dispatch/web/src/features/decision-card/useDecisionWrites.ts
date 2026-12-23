import { useQueryClient } from "@tanstack/react-query";
import { useMemo } from "react";

import { api } from "../../api/client";
import type { DecisionEntry } from "../../api/types";
import { issueDecisionsQuery } from "../doc/spec-marks";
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
  const quote = useMemo(() => anchorQuote(decision), [decision]);
  const blockId = decisionBlockId(decision);
  const keep = useKeyedWrite({
    inline: true,
    issue: issueKey,
    label: () => `${DECISION_ACT_WORDS.keep} ${name}`,
    method: "POST",
    write: (input: { block: string; document: string }, bounds) =>
      api.keepDecision(input.document, input.block, decision.text_sha256, bounds),
    onSuccess: (kept) => applyDecisionKeep(queryClient, decisionsKey, kept, decision),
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
