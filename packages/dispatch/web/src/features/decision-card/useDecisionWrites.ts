import { useQueryClient } from "@tanstack/react-query";
import { useMemo, useRef, useState } from "react";

import { api } from "../../api/client";
import { replaceQueryData } from "../../api/query-client";
import type { DecisionEntry, IssueDecisions } from "../../api/types";
import { issueDecisionsQuery } from "../doc/spec-marks";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import {
  anchorQuote,
  changeInputOf,
  changeSubject,
  changeWrite,
  decisionBlockId,
  keptDecisions,
  readChangeAnchor,
} from "./change-anchor";
import type { CardChangeAct, CardKeepAct } from "./DecisionCard";
import { DECISION_ACT_WORDS } from "./decision-card-words";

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
 * stands in (`changeCommentInput`), as `DecisionActions.tsx` writes it: the send reads the
 * document's text once, and counts which of the quote's places is the decision's own over its
 * reading (`readChangeAnchor`). With no reading - the read failed - the anchor names no place.
 * `undefined` for a decision whose headings are all it holds, which has no words to anchor on. It
 * is made from its request alone, so the store keeps it from the press, and it is the
 * decision's (`change:<decision address>`): a card drawn for the decision after a reload takes
 * up a Change the reload ended without Dispatch's verdict (`CardChangeAct.kept`). A Send that
 * stands for that kept Change (`replacing`) sends only while it is still the kept Change once the
 * send's read is done, and the kept one goes then, right before the new comment goes out, so the
 * tab holds a record of the Change all the while the read is out; one the reader retried or
 * discarded from Pending changes meanwhile sends nothing.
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
  // Read once per answer of the decisions read, which is when the decision is a new object.
  const quote = useMemo(() => anchorQuote(decision), [decision]);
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
  // Whether the send is reading the text of the document the decision's block stands in, which it
  // does before the comment goes out: Send change and a kept Change's Discard are off while it
  // does, as they are while the comment is out.
  const [reading, setReading] = useState(false);
  const { kept } = send;
  // The kept Change the store shows at the newest render, which the send reads once its anchor
  // read answers (`CardChangeAct.change`'s `replacing`).
  const keptRef = useRef(kept);
  keptRef.current = kept;
  return {
    change:
      quote === undefined
        ? undefined
        : {
            change: (body, sent, replacing) => {
              setReading(true);
              void readChangeAnchor(queryClient, decision, documentId, quote).then((anchor) => {
                setReading(false);
                if (replacing !== undefined) {
                  if (keptRef.current?.id !== replacing.id) return;
                  replacing.discard();
                }
                send.mutate({ anchor, body }, { onSuccess: sent });
              });
            },
            error: send.error,
            // The words a kept Change carried, read back from the request it was kept as.
            kept:
              kept === undefined ? undefined : { ...kept, body: changeInputOf(kept.body)?.body },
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
