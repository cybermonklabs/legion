import { useQueryClient } from "@tanstack/react-query";
import { useMemo } from "react";

import { api } from "../../api/client";
import { replaceQueryData } from "../../api/query-client";
import type { DecisionEntry, IssueDecisions } from "../../api/types";
import { issueDecisionsQuery } from "../doc/spec-marks";
import { useLoadedMarkdownEngine } from "../refs/markdown-engine";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import {
  anchorQuote,
  changeSubject,
  changeWordsOf,
  changeWrite,
  decisionBlockId,
  keptDecisions,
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
 * Its answer is written over any read of the decisions still out, which was asked before the Keep
 * and would put the decision back as waiting (`replaceQueryData`); every card that reads the
 * decisions from that key settles with it (`keptDecisions`), two copies of one decision among
 * them.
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
  /** The document the decision's block stands in (`decisionDocumentId`), which both writes
   *  name. */
  documentId: string;
  issueKey: string;
  /** The decision's heading as plain words (`useDecisionHeadingWords`), which both writes are
   *  named after (`decision-heading-words`). */
  name: string;
}): { change: CardChangeAct | undefined; keep: CardKeepAct | undefined } {
  const queryClient = useQueryClient();
  const decisionsKey = issueDecisionsQuery(issueKey, true).queryKey;
  // Read once per answer of the decisions read, which is when the decision is a new object. A
  // decision with no stored tree is read by the engine its fallback starts, so the quote is read
  // again once that engine has loaded.
  const engine = useLoadedMarkdownEngine();
  // biome-ignore lint/correctness/useExhaustiveDependencies: the engine's load is a trigger; `anchorQuote` reads the loaded engine itself
  const quote = useMemo(() => anchorQuote(decision), [decision, engine]);
  const blockId = decisionBlockId(decision);
  const keep = useKeyedWrite({
    inline: true,
    issue: issueKey,
    // A write's label holds no markup: the reading list's `decision-heading-words`.
    label: () => `${DECISION_ACT_WORDS.keep} ${name}`,
    method: "POST",
    write: (input: { block: string; document: string }, bounds) =>
      api.keepDecision(input.document, input.block, decision.text_sha256, bounds),
    onSuccess: (kept) => {
      if (kept === null) {
        void queryClient.invalidateQueries({ exact: true, queryKey: decisionsKey });
        return;
      }
      replaceQueryData<IssueDecisions>(queryClient, decisionsKey, (view) =>
        keptDecisions(view, kept, decision)
      );
    },
  });
  const send = useKeyedWrite({
    // Taken up only while the card draws the decision's controls (`DecisionCard`'s `acts`), so
    // a kept Change the card would not show stays in Pending changes.
    drawnFor:
      decision.waiting_review && !decision.replaced && quote !== undefined
        ? changeSubject(decision.ref)
        : undefined,
    inline: true,
    // A write's label holds no markup: the reading list's `decision-heading-words`. It names the
    // write as the Decisions tab names it: "Change to <heading>".
    label: () => `${DECISION_ACT_WORDS.change_to} ${name}`,
    ...changeWrite(issueKey, documentId, decision.ref),
  });
  // Whether the send is reading its anchor, and the send itself (`useChangeSend`): Send change and
  // a kept Change's Retry and Discard are held while it reads, as they are while a Change is out.
  const { reading, sendChange } = useChangeSend({ decision, documentId, queryClient, quote, send });
  const { kept } = send;
  return {
    change:
      quote === undefined || sendChange === undefined
        ? undefined
        : {
            change: sendChange,
            error: send.error,
            // The words a kept Change carried, read back from the request it was kept as.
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
