import { useQueryClient } from "@tanstack/react-query";
import { useMemo, useState } from "react";

import { api } from "../../api/client";
import { replaceQueryData } from "../../api/query-client";
import type { DecisionEntry, IssueDecisionsV2 } from "../../api/types";
import { issueDecisionsQuery } from "../doc/spec-marks";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import {
  anchorQuote,
  type ChangeAnchor,
  changeCommentInput,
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
 * Keep is the decision's state to `kept` on its own block (`decisionBlockId`), through the
 * document the read names for it (`DecisionEntry.document`, `api.keepDecision`), with the sum of
 * the text the card showed, so a decision the agent changed since is refused (`409 DECISION_CHANGED`)
 * rather than agreed with. Its answer is written over any read of the decisions still out, which
 * was asked before the Keep and would put the decision back as waiting (`replaceQueryData`);
 * every card that reads the decisions from that key settles with it (`keptDecisions`), two copies
 * of one decision among them.
 *
 * Change is a comment of the issue anchored to the decision's words in the document its block
 * stands in (`changeCommentInput`), as `DecisionActions.tsx` writes it: the send reads the
 * document's text once, and counts which of the quote's places is the decision's own over its
 * reading (`readChangeAnchor`). With no reading - the read failed - the anchor names no place.
 * `undefined` for a decision whose headings are all it holds, which has no words to anchor on.
 */
export function useDecisionWrites({
  decision,
  documentId,
  issueKey,
  name,
}: {
  decision: DecisionEntry;
  /** The document the decision's block stands in (`decisionDocumentId`), which the Change
   *  names. */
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
    // The keep names the document the read names for the decision, so a decision of the second
    // of two documents that share its block id is the one kept; an entry that names none is
    // kept through the issue (`api.keepDecision`).
    write: (input: { block: string; key: string }, bounds) =>
      api.keepDecision(
        input.key,
        input.block,
        decision.text_sha256,
        decision.document?.artifact_id,
        bounds
      ),
    onSuccess: (kept) => {
      if (kept === null) {
        void queryClient.invalidateQueries({ exact: true, queryKey: decisionsKey });
        return;
      }
      replaceQueryData<IssueDecisionsV2>(queryClient, decisionsKey, (view) =>
        keptDecisions(view, kept, decision)
      );
    },
  });
  const send = useKeyedWrite({
    inline: true,
    // A write's label holds no markup: the reading list's `decision-heading-words`. It names the
    // write as the Decisions tab names it: "Change to <heading>".
    label: () => `${DECISION_ACT_WORDS.change_to} ${name}`,
    write: (input: { anchor: ChangeAnchor; body: string }, bounds) =>
      api.createComment(issueKey, changeCommentInput(documentId, input), bounds),
  });
  // Whether the send is reading the text of the document the decision's block stands in, which it
  // does before the comment goes out: Send change is off while it does, as it is while the comment
  // is out.
  const [reading, setReading] = useState(false);
  return {
    change:
      quote === undefined
        ? undefined
        : {
            change: (body, sent) => {
              setReading(true);
              void readChangeAnchor(queryClient, decision, documentId, quote).then((anchor) => {
                setReading(false);
                send.mutate({ anchor, body }, { onSuccess: sent });
              });
            },
            error: send.error,
            pending: reading || send.isPending,
            quote,
          },
    keep:
      blockId === undefined
        ? undefined
        : {
            error: keep.error,
            keep: () => keep.mutate({ block: blockId, key: issueKey }),
            pending: keep.isPending,
          },
  };
}
